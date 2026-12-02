//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type lsblkDev struct {
	Path        string     `json:"path"`
	Type        string     `json:"type"`
	Tran        *string    `json:"tran"`
	Rm          any        `json:"rm"`
	Hotplug     any        `json:"hotplug"`
	Size        any        `json:"size"`
	Model       *string    `json:"model"`
	Vendor      *string    `json:"vendor"`
	Mountpoints []*string  `json:"mountpoints"`
	Children    []lsblkDev `json:"children"`
}

func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "1" || x == "true"
	case float64:
		return x == 1
	}
	return false
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case string:
		var n int64
		fmt.Sscan(x, &n)
		return n
	}
	return 0
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

var systemMounts = map[string]bool{"/": true, "/boot": true, "/efi": true, "/boot/efi": true, "/usr": true,
	"/var": true, "/home": true, "[SWAP]": true}

func listDisks() ([]Disk, error) {
	out, err := exec.Command("lsblk", "-J", "-b", "-o", "PATH,TYPE,TRAN,RM,HOTPLUG,SIZE,MODEL,VENDOR,MOUNTPOINTS").Output()
	if err != nil {
		return nil, fmt.Errorf("lsblk: %v", err)
	}
	var j struct {
		Blockdevices []lsblkDev `json:"blockdevices"`
	}
	if err := json.Unmarshal(out, &j); err != nil {
		return nil, err
	}
	var disks []Disk
	for _, b := range j.Blockdevices {
		if b.Type != "disk" {
			continue
		}
		d := Disk{ID: b.Path, Name: b.Path, devPath: b.Path, Size: toInt(b.Size), Bus: str(b.Tran),
			Model: cleanModel(str(b.Vendor) + " " + str(b.Model))}
		var mounts []string
		system := false
		var walk func(x lsblkDev)
		walk = func(x lsblkDev) {
			for _, m := range x.Mountpoints {
				if m != nil && *m != "" {
					mounts = append(mounts, *m)
					if systemMounts[*m] {
						system = true
					}
				}
			}
			d.partPaths = append(d.partPaths, x.Path) // preorder: the disk itself first, then its partitions
			for _, c := range x.Children {
				walk(c)
			}
		}
		walk(b)
		d.Mounts = strings.Join(mounts, ", ")
		removable := d.Bus == "usb" || d.Bus == "mmc" || truthy(b.Rm) || truthy(b.Hotplug)
		switch {
		case system:
			d.Reason = "your system runs from this disk"
		case !removable:
			d.Reason = "not a USB or removable disk"
		case d.Size == 0:
			d.Reason = "no media"
		default:
			d.Usable = true
		}
		if d.Model == "" {
			d.Model = "USB disk"
		}
		disks = append(disks, d)
	}
	return disks, nil
}

func openDiskForWriting(d *Disk, logf func(string, ...any)) (*os.File, error) {
	// Unmount everything on the stick (partitions first, then the disk itself), and turn off swap on it.
	for i := len(d.partPaths) - 1; i >= 0; i-- {
		p := d.partPaths[i]
		exec.Command("swapoff", p).Run()
		for {
			if err := exec.Command("umount", p).Run(); err != nil {
				break
			}
			logf("Unmounted %s", p)
		}
	}
	exec.Command("udevadm", "settle").Run()
	// O_EXCL on a block device fails while anything on it is still mounted.
	f, err := os.OpenFile(d.devPath, os.O_RDWR|syscall.O_EXCL, 0)
	if err != nil {
		return nil, fmt.Errorf("can't open %s (still in use? close any file manager windows on it): %v", d.devPath, err)
	}
	exec.Command("wipefs", "-a", "-q", d.devPath).Run()
	return f, nil
}

func dropCaches(f *os.File) {
	const BLKFLSBUF = 0x1261
	syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), BLKFLSBUF, 0)
	syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, 4 /* POSIX_FADV_DONTNEED */, 0, 0)
}

func afterWrite(d *Disk, logf func(string, ...any)) {
	exec.Command("sync").Run()
	exec.Command("partprobe", d.devPath).Run()
	exec.Command("blockdev", "--rereadpt", d.devPath).Run()
}

// writeImage starts the helper through pkexec (polkit asks for the password).
func writeImage(iso string, d *Disk, size int64, cancel chan struct{}) error {
	pk, err := exec.LookPath("pkexec")
	if err != nil {
		return errors.New("pkexec was not found: install polkit (sudo pacman -S polkit) to write USB sticks")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self, _ = filepath.EvalSymlinks(self)
	absISO, _ := filepath.Abs(iso)
	drainHelper()
	job.setStage("Waiting for your password", 0)
	cmd := exec.Command(pk, self, "--write-helper", "--iso", absISO, "--dev", d.ID,
		"--report", "http://"+serverAddr, "--token", token)
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if t := strings.TrimSpace(sc.Text()); t != "" {
				job.logf("%s", t)
			}
		}
	}()
	exited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if ee, ok := err.(*exec.ExitError); ok && (ee.ExitCode() == 126 || ee.ExitCode() == 127) {
			err = errors.New("the password prompt was dismissed or authorization failed")
		}
		exited <- err
	}()
	return waitHelper(exited)
}

func pickFile() (string, error) {
	home, _ := os.UserHomeDir()
	try := [][]string{
		{"zenity", "--file-selection", "--title=Choose an ISO image", "--file-filter=ISO images | *.iso", "--file-filter=All files | *"},
		{"kdialog", "--getopenfilename", home, "*.iso|ISO images"},
		{"yad", "--file", "--title=Choose an ISO image"},
	}
	for _, c := range try {
		if _, err := exec.LookPath(c[0]); err != nil {
			continue
		}
		out, err := exec.Command(c[0], c[1:]...).Output()
		if err != nil {
			return "", nil // cancelled
		}
		return strings.TrimSpace(string(out)), nil
	}
	return "", errors.New("no file dialog available (install zenity or kdialog); type the path instead")
}

func openWindow(url string) {
	home, _ := os.UserHomeDir()
	profile := filepath.Join(cacheDir(), "window-profile")
	for _, b := range []string{"chromium", "google-chrome-stable", "google-chrome", "brave", "microsoft-edge-stable", "vivaldi-stable"} {
		if p, err := exec.LookPath(b); err == nil {
			c := exec.Command(p, "--app="+url, "--window-size=1000,860", "--user-data-dir="+profile,
				"--no-first-run", "--no-default-browser-check")
			c.Dir = home
			if c.Start() == nil {
				go c.Wait()
				return
			}
		}
	}
	if c := exec.Command("xdg-open", url); c.Start() == nil {
		go c.Wait()
		return
	}
	fmt.Println("Open this address in your browser:", url)
}

func canBuildLocally() bool {
	for _, b := range []string{"pacman", "pkexec", "git"} {
		if _, err := exec.LookPath(b); err != nil {
			return false
		}
	}
	return true
}

func buildLocally(ed Edition, cancel chan struct{}) (string, error) {
	src := filepath.Join(cacheDir(), "src", ed.ID)
	var st syscall.Statfs_t
	os.MkdirAll(filepath.Dir(src), 0o755)
	if syscall.Statfs(filepath.Dir(src), &st) == nil {
		if free := int64(st.Bavail) * int64(st.Bsize); free < 15e9 {
			return "", fmt.Errorf("only %s free in %s; building needs about 15 GB", human(free), filepath.Dir(src))
		}
	}
	run := func(name string, args ...string) error {
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if l != "" {
				job.logf("%s", l)
			}
		}
		return err
	}
	url := "https://github.com/" + ed.Repo
	if _, err := os.Stat(filepath.Join(src, ".git")); err == nil {
		job.setStage("Updating "+ed.Repo, 0)
		if err := run("git", "-C", src, "pull", "--ff-only"); err != nil {
			return "", fmt.Errorf("git pull failed: %v", err)
		}
	} else {
		job.setStage("Downloading "+ed.Repo, 0)
		if err := run("git", "clone", "--depth", "1", url, src); err != nil {
			return "", fmt.Errorf("git clone failed: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(src, "buildiso")); err != nil {
		return "", fmt.Errorf("%s has no buildiso script", ed.Repo)
	}
	job.setStage("Building "+ed.Name+" (asks for your password; takes 20-60 minutes)", 0)
	script := fmt.Sprintf(`cd %q && ALG_DROP_MISSING=1 ./buildiso </dev/null; rc=$?; chown -R %d:%d out packages.x86_64 2>/dev/null; exit $rc`,
		src, os.Getuid(), os.Getgid())
	cmd := exec.Command("pkexec", "/bin/bash", "-c", script)
	pipe, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return "", err
	}
	sc := bufio.NewScanner(pipe)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		l := strings.TrimSpace(stripANSI(sc.Text()))
		if l != "" {
			job.logf("%s", l)
		}
	}
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok && (ee.ExitCode() == 126 || ee.ExitCode() == 127) {
			return "", errors.New("the password prompt was dismissed")
		}
		return "", fmt.Errorf("the build failed (%v); see the log", err)
	}
	isos, _ := filepath.Glob(filepath.Join(src, "out", ed.ID+"-*.iso"))
	var newest string
	var nt time.Time
	for _, p := range isos {
		if fi, err := os.Stat(p); err == nil && fi.ModTime().After(nt) {
			newest, nt = p, fi.ModTime()
		}
	}
	if newest == "" {
		return "", errors.New("the build finished but no ISO was found in out/")
	}
	job.logf("Built %s", newest)
	return newest, nil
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

func hideChildWindow(c *exec.Cmd) {}
