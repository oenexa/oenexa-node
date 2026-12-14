package upgrade

import (
	"context"
	"errors"
	"log"
	"os"
	"sync"
	"time"
)

var (
	fetchLatestReleaseFunc = FetchLatestRelease
	downloadFunc           = Download
	computeFileHashFunc    = ComputeFileHash
	applyBinaryFunc        = Apply
)

// Config holds all settings for the upgrade manager.
type Config struct {
	// ReleaseURL is the GitHub Releases API endpoint.
	// Defaults to DefaultReleaseURL.
	ReleaseURL string

	// CheckInterval is how often to poll for new releases.
	// Defaults to 1 hour.
	CheckInterval time.Duration

	// AutoApply: if true the manager applies a newer release immediately after
	// downloading and verifying it.  If false it only logs a notice.
	AutoApply bool

	// AllowDowngrade: if true even older releases are applied (for rollback).
	AllowDowngrade bool

	// TrustedReleasePubKeys, when non-empty (or when RequireSignedReleases is true),
	// requires downloaded release binaries to carry a valid detached ML-DSA-65
	// signature (<DownloadURL>.sig) verifiable against one of these public keys.
	TrustedReleasePubKeys [][]byte

	// RequireSignedReleases fails closed if AutoApply attempts an upgrade without
	// verified TrustedReleasePubKeys configured.
	RequireSignedReleases bool

	// PreApplyHook runs cleanly after verification succeeds and immediately before
	// binary swap/re-exec so open databases and sockets can be released.
	PreApplyHook func()

	// Disabled explicitly turns off release polling (used by dev/test configs
	// that set release_url = "" rather than falling back to the public endpoint).
	Disabled bool
}

func (c *Config) defaults() {
	if !c.Disabled && c.ReleaseURL == "" {
		c.ReleaseURL = DefaultReleaseURL
	}
	if c.CheckInterval <= 0 {
		c.CheckInterval = 1 * time.Hour
	}
}

// Manager orchestrates the full upgrade lifecycle:
//   - Periodic release checks against GitHub
//   - Download + SHA-3 verification
//   - Binary replacement via Apply
//   - On-chain upgrade scheduling via Scheduler
type Manager struct {
	cfg       Config
	scheduler *Scheduler
	applyMu   sync.Mutex
	applied   bool // only set after a verified release was successfully applied
}

// NewManager creates an upgrade Manager.
// scheduler may be nil to disable on-chain upgrade watching.
func NewManager(cfg Config, scheduler *Scheduler) *Manager {
	cfg.defaults()
	return &Manager{cfg: cfg, scheduler: scheduler}
}

// Run starts the periodic release-check loop; blocks until ctx is cancelled.
func (m *Manager) Run(ctx context.Context) {
	if m.cfg.Disabled {
		log.Println("[upgrade] release polling disabled by configuration")
		return
	}

	// Clean up any leftover .old binary from a previous upgrade.
	cleanOldBinary()

	log.Printf("[upgrade] manager started (current=%s, check_interval=%s, auto_apply=%v)",
		Current(), m.cfg.CheckInterval, m.cfg.AutoApply)

	ticker := time.NewTicker(m.cfg.CheckInterval)
	defer ticker.Stop()

	// Run one check immediately on startup.
	m.check(ctx)

	for {
		select {
		case <-ctx.Done():
			log.Println("[upgrade] manager stopped")
			return
		case <-ticker.C:
			m.check(ctx)
		}
	}
}

// check fetches the latest release and, if appropriate, downloads and applies it.
func (m *Manager) check(ctx context.Context) {
	if m.cfg.Disabled {
		return
	}
	rel, err := fetchLatestReleaseFunc(ctx, m.cfg.ReleaseURL)
	if err != nil {
		if errors.Is(err, ErrNoRelease) {
			log.Printf("[upgrade] no published releases yet (running %s)", Current())
		} else {
			log.Printf("[upgrade] release check failed: %v", err)
		}
		return
	}

	current := Current()
	isNewer := rel.Version.After(current)
	isOlder := current.After(rel.Version)

	switch {
	case rel.Version.Equal(current):
		log.Printf("[upgrade] already on latest release %s", current)
		return
	case isNewer:
		log.Printf("[upgrade] new release available: %s → %s (%s)",
			current, rel.Version, rel.ReleaseURL)
	case isOlder && m.cfg.AllowDowngrade:
		log.Printf("[upgrade] downgrade available: %s → %s", current, rel.Version)
	case isOlder:
		log.Printf("[upgrade] running newer version %s than published %s — skipping",
			current, rel.Version)
		return
	}

	if !m.cfg.AutoApply {
		log.Printf("[upgrade] auto-apply disabled; manual upgrade required to %s", rel.Version)
		return
	}

	m.applyRelease(ctx, rel)
}

// applyRelease downloads, verifies, and applies a release. Only one attempt runs
// at a time. A failed download/checksum/signature check does not consume the
// attempt, so a later poll can retry after a transient failure.
func (m *Manager) applyRelease(ctx context.Context, rel *Release) {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	if m.applied {
		return
	}

	log.Printf("[upgrade] downloading %s from %s", rel.Version, rel.DownloadURL)

	tmpPath, err := downloadFunc(ctx, rel)
	if err != nil {
		log.Printf("[upgrade] download failed: %v", err)
		return
	}

	// Re-verify on-disk checksum before replacing the binary (defence-in-depth).
	onDisk, hashErr := computeFileHashFunc(tmpPath)
	if hashErr != nil {
		log.Printf("[upgrade] on-disk hash error: %v — aborting", hashErr)
		_ = os.Remove(tmpPath)
		return
	}
	want := normalizeChecksum(rel.Checksum)
	if normalizeChecksum(onDisk) != want {
		log.Printf("[upgrade] on-disk checksum mismatch (want=%s got=%s) — aborting",
			want, onDisk)
		_ = os.Remove(tmpPath)
		return
	}

	// Verify detached ML-DSA-65 release signature whenever trusted keys are set or required.
	if m.cfg.RequireSignedReleases && len(m.cfg.TrustedReleasePubKeys) == 0 {
		log.Println("[upgrade] release signature required but no trusted maintainer public keys configured — aborting")
		_ = os.Remove(tmpPath)
		return
	}
	if len(m.cfg.TrustedReleasePubKeys) > 0 {
		sigURL := rel.SignatureURL
		if sigURL == "" && rel.DownloadURL != "" {
			sigURL = rel.DownloadURL + ".sig"
		}
		sigBytes, sigErr := fetchReleaseSignature(ctx, sigURL)
		if sigErr != nil {
			log.Printf("[upgrade] release signature fetch failed (%v) — aborting", sigErr)
			_ = os.Remove(tmpPath)
			return
		}
		if verErr := VerifyReleaseSignature(tmpPath, sigBytes, m.cfg.TrustedReleasePubKeys); verErr != nil {
			log.Printf("[upgrade] release signature invalid (%v) — aborting", verErr)
			_ = os.Remove(tmpPath)
			return
		}
	}
	log.Printf("[upgrade] verified %s (SHA-3-256 ✓); applying…", rel.Version)

	if m.cfg.PreApplyHook != nil {
		m.cfg.PreApplyHook()
	}

	// Apply does not return on success (POSIX exec / Windows exit).
	if err := applyBinaryFunc(tmpPath); err != nil {
		log.Printf("[upgrade] apply failed: %v", err)
		return
	}
	m.applied = true
}

// OnUpgradeReady is the Scheduler ready callback for a governance upgrade that
// reached its activation height. It only applies a release whose version matches
// the scheduled proposal, so an unrelated newer release cannot bypass quorum.
func (m *Manager) OnUpgradeReady(p *Proposal) {
	if p == nil || m.cfg.Disabled {
		return
	}
	log.Printf("[upgrade] scheduled upgrade %s reached activation height %d",
		p.TargetVersion, p.TargetHeight)
	if !m.cfg.AutoApply {
		log.Printf("[upgrade] auto-apply disabled; manual upgrade required to %s", p.TargetVersion)
		return
	}

	ctx := context.Background()
	rel, err := fetchLatestReleaseFunc(ctx, m.cfg.ReleaseURL)
	if err != nil {
		log.Printf("[upgrade] scheduled upgrade release check failed: %v", err)
		return
	}
	if !rel.Version.Equal(p.TargetVersion) {
		log.Printf("[upgrade] scheduled version %s does not match published release %s — skipping",
			p.TargetVersion, rel.Version)
		return
	}
	m.applyRelease(ctx, rel)
}

// OnBlock forwards the block height to the Scheduler (if configured).
func (m *Manager) OnBlock(height uint64) {
	if m.scheduler != nil {
		m.scheduler.OnBlock(height)
	}
}

// AddProposal records an on-chain upgrade proposal received from a peer.
// Called by the P2P layer when a peer broadcasts an upgrade proposal message;
// also exercised directly by the scheduler tests.
func (m *Manager) AddProposal(p *Proposal) (bool, error) {
	if m.scheduler == nil {
		return false, nil
	}
	return m.scheduler.AddProposal(p)
}
