package main

// Self-update from the GitHub releases of Howarddj/alg-usb-builder.
//
// Check: GET /repos/<repo>/releases/latest, compare its vX.Y.Z tag with our version.
// Update: download the zip for this OS, check it against the release's SHA256SUMS,
// take the executable out of it, put it in place of the running one, then start the
// new version and hand the open window over to it.
//   - Linux: the new file is renamed over the old one (the running copy keeps working).
//   - Windows: a running .exe can't be overwritten but can be renamed, so the old one
//     becomes alg-usb-builder.exe.old and is deleted the next time the app starts.

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const updateRepo = "Howarddj/alg-usb-builder"

// ---------- settings ----------

type Settings struct {
	AutoCheck   bool   `json:"autoCheck"`
	SkipVersion string `json:"skipVersion"`
}

var (
	settingsMu sync.Mutex
	settings   = Settings{AutoCheck: true}
)

func settingsPath() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = cacheDir()
	}
	return filepath.Join(d, "alg-usb-builder", "settings.json")
}

func loadSettings() {
	b, err := os.ReadFile(settingsPath())
	if err != nil {
		return
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	json.Unmarshal(b, &settings)
}

func saveSettings() error {
	settingsMu.Lock()
	b, _ := json.MarshalIndent(settings, "", "  ")
	settingsMu.Unlock()
	os.MkdirAll(filepath.Dir(settingsPath()), 0o755)
	return os.WriteFile(settingsPath(), b, 0o644)
}

// ---------- versions ----------

var semverRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)

func parseVersion(s string) ([3]int, bool) {
	m := semverRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return [3]int{}, false
	}
	var v [3]int
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

// newer reports whether version a is newer than b. A build like "1.1.0-dev+abc" counts as 1.1.0.
func newer(a, b string) bool {
	va, ok1 := parseVersion(a)
	vb, ok2 := parseVersion(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range va {
		if va[i] != vb[i] {
			return va[i] > vb[i]
		}
	}
	return false
}

// ---------- check ----------

type UpdateInfo struct {
	Checked   time.Time `json:"checked"`
	Current   string    `json:"current"`
	Latest    string    `json:"latest"`
	Available bool      `json:"available"`
	Skipped   bool      `json:"skipped"` // the user chose to skip this version
	Notes     string    `json:"notes"`
	URL       string    `json:"url"` // release page
	Size      int64     `json:"size"`
	Error     string    `json:"error"`
	CanUpdate bool      `json:"canUpdate"` // a download exists for this OS and the app can replace itself
	Why       string    `json:"why"`       // why it can't update itself
	assetURL  string
	sumsURL   string
	assetName string
}

var (
	updMu   sync.Mutex
	updInfo *UpdateInfo
)

func assetSuffix() string {
	switch runtime.GOOS {
	case "windows":
		return "-windows-x64.zip"
	default:
		return "-linux-x86_64.zip"
	}
}

func checkForUpdate() *UpdateInfo {
	info := &UpdateInfo{Checked: time.Now(), Current: version}
	req, _ := http.NewRequest("GET", githubAPI+"/repos/"+updateRepo+"/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "alg-usb-builder/"+version)
	c := &http.Client{Timeout: 20 * time.Second, Transport: client.Transport}
	resp, err := c.Do(req)
	if err != nil {
		info.Error = "couldn't reach GitHub: " + err.Error()
		return setUpdate(info)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 404:
		info.Error = "no releases found at github.com/" + updateRepo + " (it may be private)"
		return setUpdate(info)
	case resp.StatusCode == 403 || resp.StatusCode == 429:
		info.Error = "GitHub's rate limit was reached; try again later"
		return setUpdate(info)
	case resp.StatusCode != 200:
		info.Error = "GitHub: " + resp.Status
		return setUpdate(info)
	}
	var rel struct {
		Tag    string `json:"tag_name"`
		Body   string `json:"body"`
		URL    string `json:"html_url"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		info.Error = "unreadable answer from GitHub"
		return setUpdate(info)
	}
	info.Latest = strings.TrimPrefix(rel.Tag, "v")
	info.Notes, info.URL = rel.Body, rel.URL
	info.Available = newer(info.Latest, version)
	settingsMu.Lock()
	info.Skipped = info.Available && settings.SkipVersion == info.Latest
	settingsMu.Unlock()
	for _, a := range rel.Assets {
		switch {
		case strings.HasSuffix(a.Name, assetSuffix()):
			info.assetURL, info.assetName, info.Size = a.URL, a.Name, a.Size
		case a.Name == "SHA256SUMS":
			info.sumsURL = a.URL
		}
	}
	switch {
	case info.assetURL == "":
		info.Why = "this release has no download for " + runtime.GOOS
	case info.sumsURL == "":
		info.Why = "this release has no checksums, so it can't be verified"
	default:
		if err := canReplaceSelf(); err != nil {
			info.Why = err.Error()
		} else {
			info.CanUpdate = true
		}
	}
	return setUpdate(info)
}

func setUpdate(i *UpdateInfo) *UpdateInfo {
	updMu.Lock()
	updInfo = i
	updMu.Unlock()
	if i.Error != "" {
		job.logf("Update check: %s", i.Error)
	} else if i.Available {
		job.logf("Update check: version %s is available (this is %s)", i.Latest, i.Current)
	}
	return i
}

func selfPath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// canReplaceSelf checks that we can write next to our own executable.
func canReplaceSelf() error {
	self, err := selfPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(self)
	f, err := os.CreateTemp(dir, ".alg-usb-builder-write-test-*")
	if err != nil {
		return fmt.Errorf("can't write to %s, where the app is installed; download the new version from GitHub instead", dir)
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return nil
}

// cleanupOldVersion removes what an update left behind (Windows keeps the old .exe until the next start).
func cleanupOldVersion() {
	if self, err := selfPath(); err == nil {
		for i := 0; i < 10; i++ { // the old process may still be exiting
			if err := os.Remove(self + ".old"); err == nil || os.IsNotExist(err) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
}

// ---------- update ----------

func fetchAll(url string, limit int64) ([]byte, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// performUpdate downloads, verifies and installs the new version, then starts it.
// It returns the new instance's address for the window to move to.
func performUpdate(cancel chan struct{}) (string, error) {
	updMu.Lock()
	info := updInfo
	updMu.Unlock()
	if info == nil || !info.Available {
		return "", errors.New("no update available; check again first")
	}
	if !info.CanUpdate {
		return "", errors.New(info.Why)
	}
	self, err := selfPath()
	if err != nil {
		return "", err
	}

	job.setStage("Downloading version "+info.Latest, info.Size)
	resp, err := client.Get(info.assetURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("download: %s", resp.Status)
	}
	var buf bytes.Buffer
	chunk := make([]byte, 256<<10)
	for {
		if job.cancelled() {
			return "", errCancelled
		}
		n, rerr := resp.Body.Read(chunk)
		buf.Write(chunk[:n])
		job.progress(int64(buf.Len()))
		if buf.Len() > 200<<20 {
			return "", errors.New("download is unexpectedly large")
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}

	job.setStage("Checking the download", 0)
	sums, err := fetchAll(info.sumsURL, 64<<10)
	if err != nil {
		return "", fmt.Errorf("couldn't get the checksums: %v", err)
	}
	want := ""
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == info.assetName {
			want = strings.ToLower(f[0])
		}
	}
	got := sha256.Sum256(buf.Bytes())
	if want == "" {
		return "", fmt.Errorf("%s isn't listed in the release's SHA256SUMS", info.assetName)
	}
	if hex.EncodeToString(got[:]) != want {
		return "", errors.New("the download doesn't match the release's checksum, so it wasn't installed")
	}
	job.logf("SHA-256 OK: %s", want)

	exeName := "alg-usb-builder"
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		return "", fmt.Errorf("the download isn't a valid zip: %v", err)
	}
	var newExe []byte
	for _, f := range zr.File {
		if filepath.Base(f.Name) == exeName && !f.FileInfo().IsDir() {
			rc, err := f.Open()
			if err != nil {
				return "", err
			}
			newExe, err = io.ReadAll(io.LimitReader(rc, 200<<20))
			rc.Close()
			if err != nil {
				return "", err
			}
		}
	}
	if len(newExe) == 0 {
		return "", fmt.Errorf("%s not found in the download", exeName)
	}

	job.setStage("Installing version "+info.Latest, 0)
	tmp := self + ".new"
	if err := os.WriteFile(tmp, newExe, 0o755); err != nil {
		return "", err
	}
	// Make sure the new build runs before replacing anything (Linux; a GUI .exe prints nothing).
	if runtime.GOOS != "windows" {
		out, err := exec.Command(tmp, "--version").Output()
		if err != nil || !strings.HasPrefix(strings.TrimSpace(string(out)), info.Latest) {
			os.Remove(tmp)
			return "", fmt.Errorf("the new version didn't start correctly (%v %q); nothing was changed", err, strings.TrimSpace(string(out)))
		}
	}
	if runtime.GOOS == "windows" {
		os.Remove(self + ".old")
		if err := os.Rename(self, self+".old"); err != nil {
			os.Remove(tmp)
			return "", fmt.Errorf("couldn't move the old version aside: %v", err)
		}
		if err := os.Rename(tmp, self); err != nil {
			os.Rename(self+".old", self) // put it back
			os.Remove(tmp)
			return "", err
		}
	} else if err := os.Rename(tmp, self); err != nil {
		os.Remove(tmp)
		return "", err
	}
	job.logf("Installed version %s at %s", info.Latest, self)

	job.setStage("Restarting", 0)
	addr, err := startHandoff(self)
	if err != nil {
		return "", fmt.Errorf("version %s is installed; restart the app to use it (%v)", info.Latest, err)
	}
	return addr, nil
}

// startHandoff starts the newly installed app without opening a window and returns its address,
// which the current window then navigates to. This process exits shortly after.
func startHandoff(self string) (string, error) {
	cmd := exec.Command(self, "--handoff")
	cmd.Dir = filepath.Dir(self)
	hideChildWindow(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go cmd.Wait()
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if u, ok := strings.CutPrefix(sc.Text(), "Open: "); ok {
				found <- u
				io.Copy(io.Discard, out)
				return
			}
		}
	}()
	select {
	case u := <-found:
		return u, nil
	case <-time.After(15 * time.Second):
		cmd.Process.Kill()
		return "", errors.New("the new version didn't start")
	}
}

// ---------- API ----------

func handleUpdateStatus(w http.ResponseWriter, r *http.Request) (any, error) {
	settingsMu.Lock()
	s := settings
	settingsMu.Unlock()
	updMu.Lock()
	i := updInfo
	updMu.Unlock()
	return map[string]any{"settings": s, "info": i, "version": version}, nil
}

func handleUpdateCheck(w http.ResponseWriter, r *http.Request) (any, error) {
	return checkForUpdate(), nil
}

func handleUpdateSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	var req struct {
		AutoCheck   *bool   `json:"autoCheck"`
		SkipVersion *string `json:"skipVersion"`
	}
	if err := readJSON(r, &req); err != nil {
		return nil, err
	}
	settingsMu.Lock()
	if req.AutoCheck != nil {
		settings.AutoCheck = *req.AutoCheck
	}
	if req.SkipVersion != nil {
		settings.SkipVersion = *req.SkipVersion
	}
	settingsMu.Unlock()
	if err := saveSettings(); err != nil {
		return nil, fmt.Errorf("couldn't save the setting: %v", err)
	}
	updMu.Lock()
	if updInfo != nil && req.SkipVersion != nil {
		updInfo.Skipped = updInfo.Available && *req.SkipVersion == updInfo.Latest
	}
	updMu.Unlock()
	return handleUpdateStatus(w, r)
}

func handleUpdateInstall(w http.ResponseWriter, r *http.Request) (any, error) {
	cancel, err := job.start("Updating")
	if err != nil {
		return nil, errors.New("wait until the current download or write has finished")
	}
	go func() {
		addr, err := performUpdate(cancel)
		if err == nil {
			job.mu.Lock()
			job.Restart = addr
			job.mu.Unlock()
			job.finish("", nil)
			go func() {
				time.Sleep(4 * time.Second) // let the window pick up the new address
				os.Exit(0)
			}()
			return
		}
		job.finish("", err)
	}()
	return "started", nil
}
