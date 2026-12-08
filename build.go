package main

// Builds an Arch Linux ISO of the chosen flavour at USB-making time, from the current Arch repos.
// The work happens in build/build.sh, which needs Arch Linux and root. Where it runs:
//   - native: this computer is Arch Linux (via pkexec)
//   - docker / podman: an archlinux container, on any Linux or on Windows (Docker Desktop)
//   - wsl: Arch Linux on WSL (Windows: `wsl --install archlinux`)

import (
	"bufio"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed build
var buildFiles embed.FS

type Flavour struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Desc    string `json:"desc"`
	Size    string `json:"size"` // rough ISO size
	Desktop bool   `json:"desktop"`
	ALG     bool   `json:"alg"` // can be built as the ALG edition
}

// Keep in step with the case statement in build/build.sh.
var flavours = []Flavour{
	{"official", "Arch Linux", "The standard Arch ISO: a text console with the archinstall installer.", "1.3 GB", false, false},
	{"plasma", "KDE Plasma", "Full-featured, customisable desktop. Konsole, Dolphin, Kate.", "2.1 GB", true, true},
	{"gnome", "GNOME", "Clean, modern desktop. Console, Files, Text Editor.", "1.9 GB", true, true},
	{"xfce", "Xfce", "Light and traditional; good on older hardware.", "1.7 GB", true, true},
	{"cinnamon", "Cinnamon", "Familiar Windows-like layout, from Linux Mint.", "1.9 GB", true, false},
	{"mate", "MATE", "The classic GNOME 2 desktop, light and simple.", "2.0 GB", true, false},
	{"lxqt", "LXQt", "Very light Qt desktop for low-end machines.", "1.8 GB", true, false},
}

func flavourByID(id string) (Flavour, bool) {
	for _, f := range flavours {
		if f.ID == id {
			return f, true
		}
	}
	return Flavour{}, false
}

// ---------- engines ----------

type Engine struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Note   string `json:"note"`
	Root   bool   `json:"root"`   // needs the password prompt (pkexec)
	Cancel bool   `json:"cancel"` // a running build can be stopped
	cmd    string
}

func run(name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	hideChildWindow(c)
	out, err := c.CombinedOutput()
	return string(out), err
}

func listEngines() []Engine {
	var es []Engine
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("pacman"); err == nil {
			e := Engine{ID: "native", Name: "This Arch Linux system", Root: true}
			_, pkErr := exec.LookPath("pkexec")
			v, _ := run("pacman", "-Q", "archiso")
			switch {
			case pkErr != nil:
				e.Note = "needs polkit (pkexec) for the password prompt"
			case !archisoRecent(v):
				e.OK, e.Note = true, "Installs archiso, which updates your system first (pacman -Syu). Needs about 15 GB free in /var/tmp."
			default:
				e.OK, e.Note = true, "Uses your archiso ("+strings.TrimSpace(strings.TrimPrefix(v, "archiso "))+"). Needs about 15 GB free in /var/tmp."
			}
			es = append(es, e)
		}
	}
	for _, rt := range []string{"docker", "podman"} {
		p, err := exec.LookPath(rt)
		if err != nil {
			continue
		}
		e := Engine{ID: rt, Name: strings.ToUpper(rt[:1]) + rt[1:] + " (archlinux container)", cmd: p, Cancel: true}
		out, err := run(p, "info", "--format", "{{.ServerVersion}}")
		_, pkErr := exec.LookPath("pkexec")
		denied := strings.Contains(strings.ToLower(out), "permission denied")
		switch {
		case rt == "docker" && err == nil:
			e.OK, e.Note = true, "Builds in a fresh archlinux container. Needs about 15 GB free for Docker."
		case runtime.GOOS == "linux" && (rt == "podman" || denied) && pkErr == nil:
			// This user may not use the Docker daemon, and rootless Podman can't run mkarchiso:
			// run the container as root through the password prompt instead.
			e.OK, e.Root, e.Cancel = true, true, false
			e.Note = "Builds in an archlinux container, run as root (asks for your password)."
		case runtime.GOOS == "windows":
			e.Note = "Docker isn't running: start Docker Desktop, then press Refresh"
		case rt == "docker" && !denied:
			e.Note = "the Docker service isn't running (sudo systemctl start docker), then press Refresh"
		default:
			e.Note = "can't use " + rt + " as this user: " + firstLine(out)
		}
		es = append(es, e)
	}
	if runtime.GOOS == "windows" {
		e := Engine{ID: "wsl", Name: "Arch Linux on WSL", Cancel: true}
		if _, err := exec.LookPath("wsl.exe"); err != nil {
			e.Note = "WSL isn't installed"
		} else if hasWSLArch() {
			e.OK, e.Note = true, "Builds in your 'archlinux' WSL distribution (updates it first)."
		} else {
			e.Note = "To use it, run in PowerShell: wsl --install archlinux"
		}
		es = append(es, e)
	}
	return es
}

func archisoRecent(pacmanQ string) bool {
	f := strings.Fields(pacmanQ)
	if len(f) < 2 {
		return false
	}
	n, _ := strconv.Atoi(strings.SplitN(f[1], "-", 2)[0])
	return n >= 92
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func pickEngine(id string) (Engine, error) {
	es := listEngines()
	for _, e := range es {
		if (id == "" || id == "auto" || e.ID == id) && e.OK {
			return e, nil
		}
	}
	if id != "" && id != "auto" {
		for _, e := range es {
			if e.ID == id {
				return e, fmt.Errorf("%s can't be used: %s", e.Name, e.Note)
			}
		}
	}
	return Engine{}, errors.New(noEngineHelp())
}

func noEngineHelp() string {
	if runtime.GOOS == "windows" {
		return "Building needs Arch Linux to run in: install Docker Desktop, or run 'wsl --install archlinux' in PowerShell. Or download the official Arch ISO instead."
	}
	return "Building needs Arch Linux, Docker or Podman. Install Docker or Podman, or download the official Arch ISO instead."
}

// ---------- builds ----------

type BuildRequest struct {
	Flavour string `json:"flavour"`
	Engine  string `json:"engine"`
	ALG     bool   `json:"alg"` // Arch Linux GUI edition: ALG installer, themes and apps
	NVIDIA  bool   `json:"nvidia"`
	Extra   string `json:"extra"`
}

type BuildInfo struct {
	BuildRequest
	ISO    string    `json:"iso"`
	Size   int64     `json:"size"`
	Built  time.Time `json:"built"`
	Engine string    `json:"engineUsed"`
}

func isoDir() string { return filepath.Join(cacheDir(), "isos") }

// buildKey names the saved record of a flavour's newest build (ALG editions have their own).
func buildKey(flavour string, alg bool) string {
	if alg {
		return flavour + "-alg"
	}
	return flavour
}

// lastBuild returns the newest finished build of a flavour, if its ISO is still there.
func lastBuild(flavour string, alg bool) *BuildInfo {
	b, err := os.ReadFile(filepath.Join(isoDir(), buildKey(flavour, alg)+".json"))
	if err != nil {
		return nil
	}
	var bi BuildInfo
	if json.Unmarshal(b, &bi) != nil {
		return nil
	}
	if st, err := os.Stat(bi.ISO); err != nil || st.Size() != bi.Size {
		return nil
	}
	return &bi
}

var validPkg = func(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("@._+-", r)) {
			return false
		}
	}
	return s != ""
}

func (r *BuildRequest) validate() error {
	if f, ok := flavourByID(r.Flavour); !ok {
		return fmt.Errorf("unknown flavour %q", r.Flavour)
	} else if r.ALG && !f.ALG {
		return fmt.Errorf("the ALG edition exists for KDE Plasma, GNOME and Xfce only")
	}
	var keep []string
	for _, p := range strings.Fields(strings.ReplaceAll(r.Extra, ",", " ")) {
		if !validPkg(p) {
			return fmt.Errorf("%q isn't a valid package name", p)
		}
		keep = append(keep, p)
	}
	r.Extra = strings.Join(keep, " ")
	return nil
}

func randomName() string {
	b := make([]byte, 4)
	rand.Read(b)
	return "arch-usb-build-" + hex.EncodeToString(b)
}

// wslPath turns C:\Users\x into /mnt/c/Users/x.
func wslPath(p string) string {
	p = filepath.ToSlash(p)
	if len(p) >= 2 && p[1] == ':' {
		return "/mnt/" + strings.ToLower(p[:1]) + p[2:]
	}
	return p
}

var (
	buildMu     sync.Mutex
	buildCancel func() error
)

// buildISO runs build.sh in the chosen engine and returns the ISO's path on this computer.
func buildISO(req BuildRequest, cancel chan struct{}) (string, error) {
	if err := req.validate(); err != nil {
		return "", err
	}
	fl, _ := flavourByID(req.Flavour)
	eng, err := pickEngine(req.Engine)
	if err != nil {
		return "", err
	}
	out := isoDir()
	src := filepath.Join(cacheDir(), "build-src")
	for _, d := range []string{out, src} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return "", err
		}
	}
	// build.sh and the files it uses (build/alg/...) go to a folder the engine can see
	if err := fs.WalkDir(buildFiles, "build", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dst := filepath.Join(src, filepath.FromSlash(strings.TrimPrefix(p, "build/")))
		if p == "build" {
			dst = src
		}
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		data, err := buildFiles.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o755)
	}); err != nil {
		return "", err
	}
	if free := freeSpace(out); free >= 0 && free < 4e9 {
		return "", fmt.Errorf("only %s free in %s; the ISO needs up to 4 GB there", human(free), out)
	}

	args := []string{"--flavour", fl.ID}
	if req.ALG {
		args = append(args, "--alg")
	}
	if req.NVIDIA {
		args = append(args, "--nvidia")
	}
	if req.Extra != "" {
		args = append(args, "--extra", req.Extra)
	}
	owner := ""
	if runtime.GOOS == "linux" {
		owner = fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	}

	var cmd *exec.Cmd
	var outInEnv string
	name := randomName()
	switch eng.ID {
	case "native":
		outInEnv = out
		a := append([]string{"/bin/bash", filepath.Join(src, "build.sh")}, args...)
		a = append(a, "--out", out, "--owner", owner)
		if v, _ := run("pacman", "-Q", "archiso"); !archisoRecent(v) {
			a = append(a, "--update-system")
		}
		cmd = exec.Command("pkexec", a...)
	case "docker", "podman":
		outInEnv = "/out"
		a := []string{"run", "--rm", "--name", name, "--privileged", "--pull", "always",
			"-v", src + ":/src:ro", "-v", out + ":/out",
			"-v", "arch-usb-builder-pacman-cache:/var/cache/pacman/pkg",
			"docker.io/library/archlinux:latest", "bash", "/src/build.sh"}
		a = append(a, args...)
		a = append(a, "--out", "/out", "--update-system")
		if owner != "" {
			a = append(a, "--owner", owner)
		}
		if eng.Root {
			cmd = exec.Command("pkexec", append([]string{eng.cmd}, a...)...)
		} else {
			cmd = exec.Command(eng.cmd, a...)
			bin := eng.cmd
			buildMu.Lock()
			buildCancel = func() error { _, err := run(bin, "kill", name); return err }
			buildMu.Unlock()
		}
	case "wsl":
		outInEnv = wslPath(out)
		a := []string{"-d", "archlinux", "-u", "root", "--", "bash", wslPath(filepath.Join(src, "build.sh"))}
		a = append(a, args...)
		a = append(a, "--out", outInEnv, "--update-system")
		cmd = exec.Command("wsl.exe", a...)
		buildMu.Lock()
		buildCancel = func() error { _, err := run("wsl.exe", "--terminate", "archlinux"); return err }
		buildMu.Unlock()
	default:
		return "", fmt.Errorf("unknown engine %s", eng.ID)
	}
	defer func() {
		buildMu.Lock()
		buildCancel = nil
		buildMu.Unlock()
	}()
	hideChildWindow(cmd)

	job.setStage(fmt.Sprintf("Building %s with %s", fl.Name, eng.Name), 0)
	if eng.Root {
		job.logf("Asking for your password to run the build as root")
	}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return "", err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait(); pw.Close() }()
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-cancel:
		case <-finished:
			return
		}
		buildMu.Lock()
		f := buildCancel
		buildMu.Unlock()
		if f != nil {
			job.logf("Stopping the build…")
			f()
		}
	}()

	var isoInEnv, lastErr string
	var size int64
	started := time.Now()
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimRight(stripANSI(sc.Text()), "\r ")
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "@@ STAGE "):
			job.setStage(strings.TrimPrefix(line, "@@ STAGE "), 0)
		case strings.HasPrefix(line, "@@ NOTE "):
			job.logf("%s", strings.TrimPrefix(line, "@@ NOTE "))
		case strings.HasPrefix(line, "@@ ERROR "):
			lastErr = strings.TrimPrefix(line, "@@ ERROR ")
			job.logf("ERROR: %s", lastErr)
		case strings.HasPrefix(line, "@@ DONE "):
			f := strings.Fields(strings.TrimPrefix(line, "@@ DONE "))
			if len(f) >= 2 {
				isoInEnv = f[0]
				size, _ = strconv.ParseInt(f[1], 10, 64)
			}
		default:
			job.logf("%s", line)
		}
	}
	err = <-exited
	if job.cancelled() {
		return "", errCancelled
	}
	if err != nil || isoInEnv == "" {
		if lastErr != "" {
			return "", errors.New(lastErr)
		}
		if ee, ok := err.(*exec.ExitError); ok && eng.Root && (ee.ExitCode() == 126 || ee.ExitCode() == 127) {
			return "", errors.New("the password prompt was dismissed, so nothing was built")
		}
		return "", fmt.Errorf("the build failed (%v); the log above has the details", err)
	}
	iso := filepath.Join(out, filepath.Base(isoInEnv))
	if _, err := os.Stat(iso); err != nil {
		return "", fmt.Errorf("the build finished but %s isn't there", iso)
	}
	bi := BuildInfo{BuildRequest: req, ISO: iso, Size: size, Built: time.Now(), Engine: eng.ID}
	if b, err := json.MarshalIndent(bi, "", "  "); err == nil {
		os.WriteFile(filepath.Join(out, buildKey(fl.ID, req.ALG)+".json"), b, 0o644)
	}
	job.logf("Built %s (%s) in %s", filepath.Base(iso), human(size), time.Since(started).Round(time.Second))
	return iso, nil
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < '@' || s[j] > '~') {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
