package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRelease_FetchLatestRelease_Scenarios(t *testing.T) {
	assetName := binaryAssetName()
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			gr := map[string]any{
				"tag_name": "v1.2.3",
				"html_url": "https://github.com/oenexa/oenexa/releases/v1.2.3",
				"assets": []map[string]any{
					{
						"name":                 assetName,
						"browser_download_url": ts.URL + "/binary",
					},
					{
						"name":                 assetName + ".sha3sum",
						"browser_download_url": ts.URL + "/sha",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(gr)
		case "/sha":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("deadbeef1234\n"))
		case "/no-assets":
			gr := map[string]any{
				"tag_name": "v2.0.0",
				"assets":   []map[string]any{},
			}
			_ = json.NewEncoder(w).Encode(gr)
		case "/bad-tag":
			gr := map[string]any{
				"tag_name": "invalid_tag",
				"assets":   []map[string]any{},
			}
			_ = json.NewEncoder(w).Encode(gr)
		case "/bad-json":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("not-json"))
		case "/500":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer ts.Close()

	ctx := context.Background()

	// 1. Success
	rel, err := FetchLatestRelease(ctx, ts.URL+"/latest")
	if err != nil {
		t.Fatalf("FetchLatestRelease failed: %v", err)
	}
	if rel.TagName != "v1.2.3" {
		t.Fatalf("expected v1.2.3, got %s", rel.TagName)
	}

	// 2. Missing asset
	_, err = FetchLatestRelease(ctx, ts.URL+"/no-assets")
	if err == nil {
		t.Fatal("expected error for missing asset")
	}

	// 3. Bad tag
	_, err = FetchLatestRelease(ctx, ts.URL+"/bad-tag")
	if err == nil {
		t.Fatal("expected error for bad tag")
	}

	// 4. Bad JSON
	_, err = FetchLatestRelease(ctx, ts.URL+"/bad-json")
	if err == nil {
		t.Fatal("expected error for bad json")
	}

	// 5. Status 500
	_, err = FetchLatestRelease(ctx, ts.URL+"/500")
	if err == nil {
		t.Fatal("expected error for status 500")
	}

	// 6. Network error
	_, err = FetchLatestRelease(ctx, "http://127.0.0.1:0/fail")
	if err == nil {
		t.Fatal("expected network error")
	}

	// 7. Empty URL branch (calls DefaultReleaseURL)
	_, _ = FetchLatestRelease(ctx, "")

	// 8. fetchText helper directly
	client := &http.Client{}
	_, err = fetchText(ctx, client, "http://127.0.0.1:0/fail")
	if err == nil {
		t.Fatal("expected error from fetchText")
	}

	// 9. fetchText bad request
	_, _ = fetchText(ctx, client, "://invalid-url")

	// 10. FetchLatestRelease bad URL
	_, err = FetchLatestRelease(ctx, "://invalid-url")
	if err == nil {
		t.Fatal("expected error on invalid URL in FetchLatestRelease")
	}

	// 11. fetchText read failure via truncated response
	tsAbort := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("short"))
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, _ := hj.Hijack()
			conn.Close()
		}
	}))
	defer tsAbort.Close()
	_, _ = fetchText(ctx, client, tsAbort.URL)
}

func TestApplier_ApplyAndClean_Hooks(t *testing.T) {
	origExe := osExecutable
	origSym := evalSymlinks
	origReExec := reExecFunc
	origExit := osExit
	defer func() {
		osExecutable = origExe
		evalSymlinks = origSym
		reExecFunc = origReExec
		osExit = origExit
	}()

	// 1. cleanOldBinary
	tmpDir, err := os.MkdirTemp("", "clean-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	fakeExe := filepath.Join(tmpDir, "node.exe")
	_ = os.WriteFile(fakeExe, []byte("exe"), 0o755)
	fakeOld := fakeExe + ".old"
	_ = os.WriteFile(fakeOld, []byte("old"), 0o755)

	osExecutable = func() (string, error) {
		return fakeExe, nil
	}
	cleanOldBinary()
	if _, err := os.Stat(fakeOld); err == nil {
		t.Fatal("cleanOldBinary should have removed fakeOld")
	}

	// cleanOldBinary when osExecutable fails
	osExecutable = func() (string, error) {
		return "", errors.New("cannot resolve exe")
	}
	cleanOldBinary()

	// 2. Apply: osExecutable error
	err = Apply("new_binary")
	if err == nil {
		t.Fatal("expected error on osExecutable fail")
	}

	// 3. Apply: evalSymlinks error
	osExecutable = func() (string, error) {
		return fakeExe, nil
	}
	evalSymlinks = func(path string) (string, error) {
		return "", errors.New("symlink failure")
	}
	err = Apply("new_binary")
	if err == nil {
		t.Fatal("expected error on evalSymlinks fail")
	}

	// 4. Apply: rename step 1 error (fakeExe does not exist)
	evalSymlinks = func(path string) (string, error) {
		return filepath.Join(tmpDir, "missing_exe"), nil
	}
	err = Apply("new_binary")
	if err == nil {
		t.Fatal("expected error on rename missing exe")
	}

	// 5. Apply: rename step 2 error (newBinary does not exist, rollback original)
	evalSymlinks = func(path string) (string, error) {
		return fakeExe, nil
	}
	err = Apply("missing_new_binary")
	if err == nil {
		t.Fatal("expected error on rename missing new binary")
	}

	// 6. Apply: reExec failure and rollback
	fakeNew := filepath.Join(tmpDir, "new_node.exe")
	_ = os.WriteFile(fakeNew, []byte("new"), 0o755)

	reExecFunc = func(binPath string, args []string) error {
		return errors.New("re-exec simulated failure")
	}
	err = Apply(fakeNew)
	if err == nil {
		t.Fatal("expected error on reExec failure")
	}

	// 7. Apply: Success path (calls osExit(0))
	exitCalled := false
	osExit = func(code int) {
		exitCalled = true
	}
	reExecFunc = func(binPath string, args []string) error {
		return nil
	}
	// Re-create fakeExe and fakeNew
	_ = os.WriteFile(fakeExe, []byte("exe"), 0o755)
	_ = os.WriteFile(fakeNew, []byte("new"), 0o755)
	err = Apply(fakeNew)
	if err != nil || !exitCalled {
		t.Fatalf("expected success on Apply, got err: %v, exitCalled: %v", err, exitCalled)
	}

	// 8. Test reExec failure on non-existent binary.
	err = reExec("non_existent_binary_xyz_12345", []string{"cmd"})
	if err == nil {
		t.Fatal("expected error from reExec with non-existent binary")
	}
}

// TestReExec_ProcessReplacement verifies reExec inside an isolated child test
// process so POSIX syscall.Exec does not replace the outer go test runner and
// Windows child processes target a real test rather than emitting no-test warnings.
func TestReExec_ProcessReplacement(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	if os.Getenv("OENEXA_REEXEC_OUTER") == "1" {
		if err := reExec(exe, []string{exe, "-test.run=^TestReExecHelperTarget$"}); err != nil {
			t.Fatalf("reExec failed: %v", err)
		}
		return
	}
	cmd := exec.Command(exe, "-test.run=^TestReExec_ProcessReplacement$")
	cmd.Env = append(os.Environ(), "OENEXA_REEXEC_OUTER=1", "OENEXA_REEXEC_INNER=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reExec child failed: %v\noutput:\n%s", err, string(out))
	}
}

// TestReExecHelperTarget is the target invoked by TestReExec_ProcessReplacement.
func TestReExecHelperTarget(t *testing.T) {
	if os.Getenv("OENEXA_REEXEC_INNER") != "1" {
		return
	}
}
