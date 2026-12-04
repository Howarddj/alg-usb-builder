//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const createNoWindow = 0x08000000

func hidden(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return c
}

func powershell(script string) ([]byte, error) {
	out, err := hidden("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script).Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return out, fmt.Errorf("powershell: %v: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return out, err
}

// Win32_DiskDrive works without admin rights; the drive letters on each disk tell us the system disk.
const listScript = `$ErrorActionPreference='SilentlyContinue'
$sys = $env:SystemDrive
$list = foreach ($d in Get-CimInstance Win32_DiskDrive) {
  $letters = @($d | Get-CimAssociatedInstance -ResultClassName Win32_DiskPartition |
               Get-CimAssociatedInstance -ResultClassName Win32_LogicalDisk | ForEach-Object { $_.DeviceID })
  [pscustomobject]@{ Index=[int]$d.Index; Model=[string]$d.Model; Size=[int64]$d.Size; Iface=[string]$d.InterfaceType;
    Media=[string]$d.MediaType; PnP=[string]$d.PNPDeviceID; Letters=($letters -join ', '); System=($letters -contains $sys) }
}
ConvertTo-Json -Compress -InputObject @($list)`

func listDisks() ([]Disk, error) {
	out, err := powershell(listScript)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Index   int
		Model   string
		Size    int64
		Iface   string
		Media   string
		PnP     string
		Letters string
		System  bool
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("reading the disk list: %v", err)
	}
	var disks []Disk
	for _, r := range raw {
		d := Disk{ID: strconv.Itoa(r.Index), Name: fmt.Sprintf("Disk %d", r.Index), Model: cleanModel(r.Model),
			Size: r.Size, Bus: r.Iface, Mounts: r.Letters, devPath: fmt.Sprintf(`\\.\PhysicalDrive%d`, r.Index)}
		usb := strings.EqualFold(r.Iface, "USB") || strings.HasPrefix(strings.ToUpper(r.PnP), "USBSTOR") ||
			strings.Contains(strings.ToUpper(r.PnP), "UASPSTOR") || strings.Contains(strings.ToLower(r.Media), "removable")
		switch {
		case r.System || r.Index == 0 && !usb:
			d.Reason = "Windows runs from this disk"
		case !usb:
			d.Reason = "not a USB or removable disk"
		case r.Size == 0:
			d.Reason = "no media"
		default:
			d.Usable = true
		}
		if usb && d.Bus != "USB" {
			d.Bus = "USB"
		}
		disks = append(disks, d)
	}
	return disks, nil
}

func diskpart(script string) (string, error) {
	f, err := os.CreateTemp("", "alg-usb-*.txt")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	f.WriteString(script)
	f.Close()
	out, err := hidden("diskpart.exe", "/s", f.Name()).CombinedOutput()
	return string(out), err
}

func openDiskForWriting(d *Disk, logf func(string, ...any)) (*os.File, error) {
	// "clean" removes every partition, which also dismounts the stick's volumes.
	logf("Clearing the partitions on %s", d.Name)
	if out, err := diskpart(fmt.Sprintf("select disk %s\r\nattributes disk clear readonly noerr\r\nonline disk noerr\r\nclean\r\n", d.ID)); err != nil {
		return nil, fmt.Errorf("diskpart clean failed: %v\n%s", err, out)
	}
	time.Sleep(2 * time.Second)
	p, _ := syscall.UTF16PtrFromString(d.devPath)
	const fileFlagWriteThrough = 0x80000000
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, fileFlagWriteThrough, 0)
	if err != nil {
		return nil, fmt.Errorf("can't open %s: %v", d.Name, err)
	}
	return os.NewFile(uintptr(h), d.devPath), nil
}

func dropCaches(f *os.File) {}

func afterWrite(d *Disk, logf func(string, ...any)) {
	diskpart("rescan\r\n")
}

var (
	shell32       = syscall.NewLazyDLL("shell32.dll")
	shellExecuteW = shell32.NewProc("ShellExecuteExW")
)

type shellExecuteInfo struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIconMonitor uintptr
	hProcess     syscall.Handle
}

func quoteArg(s string) string { return syscall.EscapeArg(s) }

// writeImage starts the helper with administrator rights (the UAC prompt).
func writeImage(iso string, d *Disk, size int64, cancel chan struct{}) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	absISO, _ := filepath.Abs(iso)
	params := strings.Join([]string{"--write-helper", "--iso", quoteArg(absISO), "--dev", d.ID,
		"--report", "http://" + serverAddr, "--token", token}, " ")
	drainHelper()
	job.setStage("Waiting for administrator permission", 0)
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(self)
	par, _ := syscall.UTF16PtrFromString(params)
	info := shellExecuteInfo{fMask: 0x00000040 /* SEE_MASK_NOCLOSEPROCESS */, lpVerb: verb, lpFile: file, lpParameters: par, nShow: 0}
	info.cbSize = uint32(unsafe.Sizeof(info))
	if ok, _, e := shellExecuteW.Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		if errno, _ := e.(syscall.Errno); errno == 1223 {
			return errors.New("administrator permission was declined, so nothing was written")
		}
		return fmt.Errorf("couldn't start the writer: %v", e)
	}
	exited := make(chan error, 1)
	go func() {
		defer syscall.CloseHandle(info.hProcess)
		syscall.WaitForSingleObject(info.hProcess, syscall.INFINITE)
		var code uint32
		syscall.GetExitCodeProcess(info.hProcess, &code)
		if code != 0 {
			exited <- fmt.Errorf("the writer exited with code %d", code)
			return
		}
		exited <- nil
	}()
	return waitHelper(exited)
}

func pickFile() (string, error) {
	out, err := hidden("powershell.exe", "-STA", "-NoProfile", "-Command",
		`Add-Type -AssemblyName System.Windows.Forms; $d = New-Object System.Windows.Forms.OpenFileDialog; `+
			`$d.Filter = 'ISO images (*.iso)|*.iso|All files (*.*)|*.*'; $d.Title = 'Choose an ISO image'; `+
			`if ($d.ShowDialog() -eq 'OK') { $d.FileName }`).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func openWindow(url string) {
	profile := filepath.Join(cacheDir(), "window-profile")
	var cands []string
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LocalAppData"} {
		if base := os.Getenv(env); base != "" {
			cands = append(cands, filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`),
				filepath.Join(base, `Google\Chrome\Application\chrome.exe`))
		}
	}
	for _, p := range cands {
		if _, err := os.Stat(p); err == nil {
			c := exec.Command(p, "--app="+url, "--window-size=1000,860", "--user-data-dir="+profile,
				"--no-first-run", "--no-default-browser-check")
			if c.Start() == nil {
				go c.Wait()
				return
			}
		}
	}
	hidden("rundll32.exe", "url.dll,FileProtocolHandler", url).Start()
}

func hideChildWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

var getDiskFreeSpaceExW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

func freeSpace(dir string) int64 {
	p, _ := syscall.UTF16PtrFromString(dir)
	var free uint64
	if ok, _, _ := getDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&free)), 0, 0); ok == 0 {
		return -1
	}
	return int64(free)
}

// hasWSLArch reports whether an "archlinux" WSL distribution is installed. wsl.exe -l prints UTF-16.
func hasWSLArch() bool {
	out, err := hidden("wsl.exe", "-l", "-q").Output()
	if err != nil {
		return false
	}
	s := strings.ReplaceAll(string(out), "\x00", "")
	for _, l := range strings.Split(s, "\n") {
		if strings.EqualFold(strings.TrimSpace(l), "archlinux") {
			return true
		}
	}
	return false
}
