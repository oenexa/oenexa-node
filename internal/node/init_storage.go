package node

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/oenexa/oenexa/internal/consensus"
	"github.com/oenexa/oenexa/internal/core"
	"github.com/oenexa/oenexa/internal/crypto"
	"github.com/oenexa/oenexa/internal/keystore"
	"github.com/oenexa/oenexa/internal/state"
	"github.com/oenexa/oenexa/internal/storage"
)

func chainIDOrDefault(networkID uint64) uint64 {
	if networkID == 0 {
		return core.ChainID
	}
	return networkID
}

// initWallet loads the configured keystore or creates an ephemeral/new wallet.
func (n *Node) initWallet(keystorePassword string) error {
	ksPath := resolveDataPath(n.cfg.Node.DataDir, n.cfg.Node.KeystoreFile)
	var wallet *crypto.Wallet
	var err error
	if n.approval != nil && (n.cfg.Node.MinerEnabled || keystorePassword != "") {
		if keystorePassword == "" {
			return errors.New("mainnet signer requires an existing encrypted keystore")
		}
		wallet, err = keystore.Decrypt(ksPath, keystorePassword)
	} else {
		wallet, err = loadOrCreateWallet(ksPath, keystorePassword)
	}
	if err != nil {
		return fmt.Errorf("wallet: %w", err)
	}
	n.wallet = wallet
	log.Printf("[node] validator address: %s", crypto.AddressToHex(wallet.Address))
	return nil
}

// initStorage opens and migrates the LevelDB block and state databases.
func (n *Node) initStorage() error {
	blocksDir := resolveDataPath(n.cfg.Node.DataDir, n.cfg.Storage.BlocksDir)
	stateDir := resolveDataPath(n.cfg.Node.DataDir, n.cfg.Storage.StateDir)

	if err := os.MkdirAll(blocksDir, 0o700); err != nil {
		return fmt.Errorf("mkdir blocks: %w", err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("mkdir state: %w", err)
	}

	bdb, err := storage.Open(blocksDir)
	if err != nil {
		return fmt.Errorf("open block db: %w", err)
	}
	sdb, err := storage.Open(stateDir)
	if err != nil {
		_ = bdb.Close()
		return fmt.Errorf("open state db: %w", err)
	}

	n.blockDB = bdb
	n.stateDB = sdb
	n.blockStore = storage.NewBlockStore(bdb)
	n.stateStore = storage.NewStateStore(sdb)

	if err := n.checkGenesisStores(); err != nil {
		return err
	}
	if err := n.blockStore.Migrate(); err != nil {
		return fmt.Errorf("migrate block store: %w", err)
	}
	return nil
}

// initStateAndChain bootstraps genesis or resumes persisted chain state and returns
// the ordered block slice along with the initial validator addresses.
func (n *Node) initStateAndChain() ([]*core.Block, [][crypto.AddressSize]byte, error) {
	initialValidators, err := n.resolveInitialValidators()
	if err != nil {
		return nil, nil, err
	}

	var genesisCfg *core.GenesisConfig
	if n.approval != nil {
		genesisCfg = n.approval.Config
	} else {
		genesisCfg = core.DefaultGenesisConfig(initialValidators)
		genesisCfg.ChainID = int(n.cfg.Chain.NetworkID) // #nosec G115 -- NetworkID is uint32 chain identifier
	}
	if err := genesisCfg.Validate(); err != nil {
		return nil, nil, fmt.Errorf("validate genesis config: %w", err)
	}
	genesisBlock := genesisCfg.Build()

	hasTip, err := n.blockStore.HasTip()
	if err != nil {
		return nil, nil, fmt.Errorf("check persisted chain tip: %w", err)
	}
	storedTip, storedTipHash, err := n.blockStore.GetTip()
	if err != nil {
		return nil, nil, fmt.Errorf("read persisted chain tip: %w", err)
	}

	if !hasTip {
		if err := n.initFreshGenesis(genesisCfg, genesisBlock); err != nil {
			return nil, nil, err
		}
	} else {
		storedTip, err = n.resumeState(storedTip, storedTipHash)
		if err != nil {
			return nil, nil, err
		}
	}

	if err := n.verifyMainnetTip(); err != nil {
		return nil, nil, err
	}
	persistedGenesis := genesisBlock
	if hasTip && n.approval == nil {
		if diskGen, err := n.blockStore.GetBlockByHeight(0); err == nil && diskGen != nil {
			persistedGenesis = diskGen
		}
	}
	chain := n.loadChain(persistedGenesis, storedTip)
	return chain, initialValidators, nil
}

func (n *Node) resolveInitialValidators() ([][crypto.AddressSize]byte, error) {
	if len(n.cfg.Chain.Validators) == 0 {
		return [][crypto.AddressSize]byte{n.wallet.Address}, nil
	}
	validators := make([][crypto.AddressSize]byte, 0, len(n.cfg.Chain.Validators))
	for _, vHex := range n.cfg.Chain.Validators {
		addr, err := crypto.HexToAddress(vHex)
		if err != nil {
			return nil, fmt.Errorf("invalid validator address in config: %w", err)
		}
		validators = append(validators, addr)
	}
	return validators, nil
}

func (n *Node) initFreshGenesis(genesisCfg *core.GenesisConfig, genesisBlock *core.Block) error {
	log.Println("[node] initializing from the genesis block …")
	st := state.NewStateDB()
	for addr, bal := range genesisCfg.Allocations {
		st.SetAccount(addr, &state.Account{Balance: bal})
	}
	if err := n.blockStore.PutBlock(genesisBlock); err != nil {
		return fmt.Errorf("persist genesis block: %w", err)
	}
	if err := n.stateStore.SaveState(st); err != nil {
		return fmt.Errorf("persist genesis state: %w", err)
	}
	if err := n.pinGenesis(); err != nil {
		return err
	}
	if err := n.blockStore.UpdateTip(0, genesisBlock.Hash); err != nil {
		return fmt.Errorf("persist genesis tip: %w", err)
	}
	loadedSt, err := n.stateStore.LoadState()
	if err != nil {
		return fmt.Errorf("hydrate genesis state trie: %w", err)
	}
	n.st = loadedSt
	log.Printf("[node] genesis block hash: %s", crypto.ToHex(genesisBlock.Hash))
	return nil
}

func (n *Node) resumeState(storedTip uint64, storedTipHash [crypto.HashSize]byte) (uint64, error) {
	log.Printf("[node] loading state (tip height=%d hash=%s)…", storedTip, crypto.ToHex(storedTipHash)[:12]+"…")
	st, err := n.stateStore.LoadState()
	if err != nil {
		return 0, fmt.Errorf("load state: %w", err)
	}
	if nextBlk, err := n.blockStore.GetBlockByHeight(storedTip + 1); err == nil && nextBlk != nil {
		if nextBlk.Header.PrevHash == storedTipHash && nextBlk.Header.StateRoot == st.PreviewRoot() {
			if err := n.blockStore.UpdateTip(nextBlk.Header.Height, nextBlk.Hash); err == nil {
				storedTip = nextBlk.Header.Height
				log.Printf("[node] recovered uncommitted tip pointer to height %d", storedTip)
			}
		}
	}
	n.st = st
	log.Printf("[node] state loaded: %d accounts", st.Len())
	return storedTip, nil
}

// loadChain reads the genesis block plus a bounded trailing window of persisted blocks
// ending at tip, cleanly supporting both pruned and snapshot-fast-synced nodes whose
// earliest historical heights (1..prunedBelow-1) have been pruned from disk.
func (n *Node) loadChain(genesis *core.Block, tip uint64) []*core.Block {
	chain := []*core.Block{genesis}
	if tip == 0 {
		return chain
	}
	startH := uint64(1)
	if prunedBelow, err := n.blockStore.PrunedBelow(); err == nil && prunedBelow > startH {
		startH = prunedBelow
	}
	if tip >= consensus.RetainedChainTailBlocks {
		windowStart := tip - consensus.RetainedChainTailBlocks + 1
		if windowStart > startH {
			startH = windowStart
		}
	}
	for h := startH; h > 0 && h <= tip; h++ {
		blk, err := n.blockStore.GetBlockByHeight(h)
		if err != nil || blk == nil {
			if len(chain) == 1 {
				// Gap before tip (e.g. snapshot at tip only): keep scanning forward.
				continue
			}
			break
		}
		chain = append(chain, blk)
	}
	return chain
}

// resolveDataPath resolves a possibly relative path against the data directory.
func resolveDataPath(dataDir, rel string) string {
	if filepath.IsAbs(rel) {
		return rel
	}
	if dataDir == "" {
		dataDir = "."
	}
	if len(dataDir) >= 2 && dataDir[:2] == "~/" {
		if home, err := os.UserHomeDir(); err == nil {
			dataDir = filepath.Join(home, dataDir[2:])
		}
	}
	return filepath.Join(dataDir, rel)
}

// loadOrCreateWallet loads a wallet from the keystore file, or creates and saves one.
func loadOrCreateWallet(ksPath, password string) (*crypto.Wallet, error) {
	if _, err := os.Stat(ksPath); os.IsNotExist(err) {
		if password == "" {
			w, err := crypto.NewWallet()
			if err != nil {
				return nil, fmt.Errorf("generate ephemeral wallet: %w", err)
			}
			log.Println("[keystore] no keystore file; generated ephemeral wallet (not saved)")
			return w, nil
		}
		w, err := crypto.NewWallet()
		if err != nil {
			return nil, fmt.Errorf("generate wallet: %w", err)
		}
		if err := keystore.Encrypt(ksPath, password, w); err != nil {
			w.Zeroize()
			return nil, fmt.Errorf("save keystore: %w", err)
		}
		log.Printf("[keystore] new wallet saved to %s", ksPath)
		return w, nil
	}
	if password == "" {
		return nil, fmt.Errorf("keystore file %s exists but no password supplied (use --password)", ksPath)
	}
	w, err := keystore.Decrypt(ksPath, password)
	if err != nil {
		return nil, err
	}
	log.Printf("[keystore] loaded wallet from %s", ksPath)
	return w, nil
}
