package genesis

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oenexa/oenexa/internal/config"
	"github.com/oenexa/oenexa/internal/crypto"
)

func newWallet(t *testing.T) *crypto.Wallet {
	t.Helper()
	w, err := crypto.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Zeroize)
	return w
}

func fixture(t *testing.T) Input {
	t.Helper()
	in := Input{TimestampNS: 1735689600000000000, Treasury: crypto.ToHex(newWallet(t).Address), Liquidity: crypto.ToHex(newWallet(t).Address), Staking: crypto.ToHex(newWallet(t).Address)}
	for range minValidators {
		w := newWallet(t)
		in.Validators = append(in.Validators, Validator{Address: crypto.ToHex(w.Address), PublicKey: hex.EncodeToString(w.PublicKey), Power: 1})
	}
	return in
}

func put(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidDraft(t *testing.T) {
	for label, change := range map[string]func(*Input){
		"zero timestamp":      func(i *Input) { i.TimestampNS = 0 },
		"invalid key":         func(i *Input) { i.Validators[0].PublicKey = "00" },
		"malformed reserve":   func(i *Input) { i.Treasury = "0x1" },
		"reserve reuse":       func(i *Input) { i.Staking = i.Liquidity },
		"validator reserve":   func(i *Input) { i.Staking = i.Validators[2].Address },
		"duplicate validator": func(i *Input) { i.Validators[0] = i.Validators[1] },
		"wrong address":       func(i *Input) { i.Validators[2].Address = i.Validators[1].Address },
		"unequal powers":      func(i *Input) { i.Validators[2].Power = 2 },
		"short roster":        func(i *Input) { i.Validators = i.Validators[:1] },
		"excessive roster":    func(i *Input) { i.Validators = make([]Validator, maxValidators+1) },
	} {
		t.Run("Given "+label+", When preparing, Then reject the draft", func(t *testing.T) {
			// Given
			in := fixture(t)
			change(&in)
			// When
			_, err := Prepare(in)
			// Then
			if err == nil {
				t.Fatal("invalid draft accepted")
			}
		})
	}
}

func TestManifestReconstruction(t *testing.T) {
	for _, scenario := range []string{"garbled", "extra data", "empty input", "wrong protocol", "extra amount", "wrong root", "duplicate key", "wrong network"} {
		t.Run("Given a pinned digest with "+scenario+", When signing, Then refuse noncanonical bytes", func(t *testing.T) {
			// Given
			w, other := newWallet(t), newWallet(t)
			raw, err := Prepare(fixture(t))
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "garbled":
				raw = []byte("{")
			case "extra data":
				raw = append(raw, ' ')
			case "empty input":
				raw = []byte("{}")
			case "wrong protocol":
				raw = bytes.Replace(raw, []byte(`"protocol_version":1`), []byte(`"protocol_version":2`), 1)
			case "wrong network":
				raw = bytes.Replace(raw, []byte(`"network_id":1`), []byte(`"network_id":2`), 1)
			case "extra amount":
				raw = bytes.Replace(raw, []byte(`"staking_nano":2`), []byte(`"staking_nano":3`), 1)
			case "wrong root":
				raw = bytes.Replace(raw, []byte(`"state_root":"`), []byte(`"state_root":"a`), 1)
			case "duplicate key":
				raw = append([]byte(`{"network_id":1,`), raw[1:]...)
			}
			path := filepath.Join(t.TempDir(), "review.json")
			put(t, path, raw)
			c := config.ChainConfig{NetworkID: 1, GenesisManifest: path, GenesisDigest: crypto.ToHex(crypto.Hash256(raw)), GenesisSigners: []string{hex.EncodeToString(w.PublicKey), hex.EncodeToString(other.PublicKey)}}
			// When
			err = Sign(c, w)
			// Then
			if err == nil {
				t.Fatal("signed invalid data")
			}
		})
	}
}

func TestOfflineApprovals(t *testing.T) {
	t.Run("Given two pinned signers, When signatures are checked, Then every independent approval must match", func(t *testing.T) {
		// Given
		w, other := newWallet(t), newWallet(t)
		draft, path := filepath.Join(t.TempDir(), "draft.json"), filepath.Join(t.TempDir(), "genesis.json")
		input := fixture(t)
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		put(t, draft, raw)
		data, err := PrepareFile(draft)
		if err != nil {
			t.Fatal(err)
		}
		put(t, path, data)
		c := config.ChainConfig{NetworkID: 1, GenesisManifest: path, GenesisDigest: crypto.ToHex(crypto.Hash256(data)), GenesisSigners: []string{hex.EncodeToString(w.PublicKey), hex.EncodeToString(other.PublicKey)}}
		// When
		if err = Sign(c, newWallet(t)); err == nil {
			t.Fatal("unknown signer")
		}
		broken := *w
		broken.PrivateKey = nil
		if err = Sign(c, &broken); err == nil {
			t.Fatal("missing key")
		}
		broken.PrivateKey = other.PrivateKey
		if err = Sign(c, &broken); err == nil {
			t.Fatal("mismatched key")
		}
		for _, key := range []*crypto.Wallet{w, other} {
			if _, err = Verify(c); err == nil {
				t.Fatal("incomplete ceremony")
			}
			if err = Sign(c, key); err != nil {
				t.Fatal(err)
			}
			if err = Sign(c, key); err == nil {
				t.Fatal("overwritten signature")
			}
		}
		a, err := Verify(c)
		// Then
		if err != nil || crypto.ToHex(a.Digest) != c.GenesisDigest {
			t.Fatal("missing approval")
		}
		put(t, signaturePath(path, crypto.ToHex(w.Address)), make([]byte, crypto.SignatureSize))
		if _, err = Verify(c); err == nil {
			t.Fatal("invalid signature")
		}
		for _, bad := range []config.ChainConfig{{}, {NetworkID: 1}, {NetworkID: 1, GenesisManifest: path, GenesisSigners: []string{"bad", "key"}}} {
			if _, err = Verify(bad); err == nil {
				t.Fatal("invalid trust settings")
			}
		}
		c.GenesisDigest = ""
		if _, err = Verify(c); err == nil {
			t.Fatal("empty pin")
		}
		c.GenesisManifest = draft + ".missing"
		if _, err = Verify(c); err == nil {
			t.Fatal("missing file")
		}
		c.GenesisSigners[1] = c.GenesisSigners[0]
		if _, err = Verify(c); err == nil {
			t.Fatal("duplicate key")
		}
	})
}

func TestFileBounds(t *testing.T) {
	for _, name := range []string{"missing", "directory", "too large", "trailing", "unknown"} {
		t.Run("Given "+name+", When reading a draft, Then refuse invalid input", func(t *testing.T) {
			// Given
			path := filepath.Join(t.TempDir(), "draft.json")
			switch name {
			case "directory":
				path = filepath.Dir(path)
			case "too large":
				put(t, path, make([]byte, maxBytes+1))
			case "trailing":
				put(t, path, []byte("{}{}"))
			case "unknown":
				put(t, path, []byte(`{"extra":true}`))
			}
			// When
			_, err := PrepareFile(path)
			// Then
			if err == nil {
				t.Fatal("accepted invalid file")
			}
		})
	}
}

func TestUnavailableDirectory(t *testing.T) {
	t.Run("Given missing input or parent, When opening within a directory, Then propagate the error", func(t *testing.T) {
		// Given
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		// When
		_, fileErr := readBounded(root, "missing", maxBytes)
		_, dirErr := PrepareFile(filepath.Join(dir, "missing", "manifest.json"))
		// Then
		writeErr := WriteArtifact(filepath.Join(dir, "missing", "test.json"), []byte("{}"))
		if fileErr == nil || dirErr == nil || writeErr == nil {
			t.Fatal("missing input accepted")
		}
	})
}
