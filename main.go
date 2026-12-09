// ALG USB Builder: makes a bootable Arch Linux USB stick, building the ISO in the chosen flavour.
// Runs on Linux and Windows. The interface is a local web page shown in an app window
// (Edge/Chromium --app) or the default browser; it is served on 127.0.0.1 only and every
// API call needs a per-launch secret token.
package main

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

var version = "1.3.1"

//go:embed ui/*
var uiFiles embed.FS

// ---------- job state shared with the UI ----------

type Job struct {
	mu       sync.Mutex
	Running  bool     `json:"running"`
	Stage    string   `json:"stage"`
	Done     int64    `json:"done"`
	Total    int64    `json:"total"`
	Speed    float64  `json:"speed"` // bytes/s
	Log      []string `json:"log"`
	Error    string   `json:"error"`
	Finished bool     `json:"finished"`
	Result   string   `json:"result"`  // e.g. path of the ISO that is ready
	Restart  string   `json:"restart"` // after an update: the new instance's address
	cancel   chan struct{}
	lastT    time.Time
	lastB    int64
}

var job = &Job{}

func (j *Job) start(stage string) (chan struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.Running {
		return nil, errors.New("something is already running")
	}
	j.Running, j.Stage, j.Done, j.Total, j.Speed = true, stage, 0, 0, 0
	j.Error, j.Finished, j.Result, j.Log, j.Restart = "", false, "", nil, ""
	j.cancel = make(chan struct{})
	j.lastT, j.lastB = time.Now(), 0
	return j.cancel, nil
}

func (j *Job) logf(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	log.Print(line)
	j.mu.Lock()
	j.Log = append(j.Log, line)
	if len(j.Log) > 400 {
		j.Log = j.Log[len(j.Log)-400:]
	}
	j.mu.Unlock()
}

func (j *Job) setStage(s string, total int64) {
	j.mu.Lock()
	j.Stage, j.Total, j.Done, j.Speed = s, total, 0, 0
	j.lastT, j.lastB = time.Now(), 0
	j.mu.Unlock()
	j.logf("%s", s)
}

func (j *Job) progress(done int64) {
	j.mu.Lock()
	j.Done = done
	if dt := time.Since(j.lastT).Seconds(); dt >= 1 {
		j.Speed = float64(done-j.lastB) / dt
		j.lastT, j.lastB = time.Now(), done
	}
	j.mu.Unlock()
}

func (j *Job) finish(result string, err error) {
	j.mu.Lock()
	j.Running, j.Finished, j.Result = false, true, result
	if err != nil {
		j.Error = err.Error()
	}
	j.mu.Unlock()
	if err != nil {
		j.logf("ERROR: %v", err)
	}
}

func (j *Job) cancelled() bool {
	select {
	case <-j.cancel:
		return true
	default:
		return false
	}
}

var errCancelled = errors.New("cancelled")

// ---------- HTTP API ----------

var token, serverAddr string

func api(h func(w http.ResponseWriter, r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Only our own page may call the API: secret token + same-origin checks.
		if r.Header.Get("X-Token") != token || !strings.HasPrefix(r.Host, "127.0.0.1:") ||
			(r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+r.Host) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		v, err := h(w, r)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(v)
	}
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<16)).Decode(v)
}

var lastSeen = time.Now()
var lastSeenMu sync.Mutex

func main() {
	writeHelper := flag.Bool("write-helper", false, "internal: write an image as root (Linux, via pkexec)")
	hIso := flag.String("iso", "", "internal")
	hDev := flag.String("dev", "", "internal")
	noBrowser := flag.Bool("no-browser", false, "don't open a window; print the address")
	handoff := flag.Bool("handoff", false, "internal: started by an update; the old window moves over to this instance")
	port := flag.Int("port", 0, "port to listen on (default: random)")
	showVersion := flag.Bool("version", false, "print the version")
	cliBuild := flag.String("build", "", "build this flavour's ISO without the window (official, plasma, gnome, xfce, cinnamon, mate, lxqt)")
	cliEngine := flag.String("engine", "auto", "with --build: native, docker, podman, wsl or auto")
	cliAlg := flag.Bool("alg", false, "with --build: the ALG edition (plasma, gnome or xfce): ALG installer, themes and apps")
	cliNvidia := flag.Bool("nvidia", false, "with --build: add the NVIDIA driver (nvidia-open)")
	cliExtra := flag.String("extra", "", "with --build: extra packages, space-separated")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}
	if *writeHelper {
		os.Exit(runWriteHelper(*hIso, *hDev))
	}
	if *cliBuild != "" {
		log.SetOutput(os.Stdout)
		log.SetFlags(log.Ltime)
		cancel, _ := job.start("Building")
		iso, err := buildISO(BuildRequest{Flavour: *cliBuild, Engine: *cliEngine, ALG: *cliAlg, NVIDIA: *cliNvidia, Extra: *cliExtra}, cancel)
		if err != nil {
			fmt.Fprintln(os.Stderr, "build failed:", err)
			os.Exit(1)
		}
		fmt.Println("ISO:", iso)
		return
	}
	os.MkdirAll(cacheDir(), 0o755)
	loadSettings()
	go cleanupOldVersion()
	logPath := filepath.Join(cacheDir(), "alg-usb-builder.log")
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > 1<<20 {
		os.Rename(logPath, logPath+".1") // keep one previous log
	}
	if lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		log.SetOutput(lf)
		log.Printf("ALG USB Builder %s starting (%s/%s)", version, runtime.GOOS, runtime.GOARCH)
	}

	b := make([]byte, 16)
	rand.Read(b)
	token = hex.EncodeToString(b)

	ui, _ := fs.Sub(uiFiles, "ui")
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			if r.URL.Query().Get("t") != token {
				http.Error(w, "Open the app from its own window.", http.StatusForbidden)
				return
			}
			page, _ := fs.ReadFile(ui, "index.html")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'")
			w.Write([]byte(strings.Replace(string(page), "%TOKEN%", token, 1)))
			return
		}
		http.FileServer(http.FS(ui)).ServeHTTP(w, r)
	})
	mux.HandleFunc("/api/info", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]any{"version": version, "os": runtime.GOOS, "cache": cacheDir(), "flavours": flavours}, nil
	}))
	mux.HandleFunc("/api/status", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		lastSeenMu.Lock()
		lastSeen = time.Now()
		lastSeenMu.Unlock()
		job.mu.Lock()
		defer job.mu.Unlock()
		return map[string]any{"running": job.Running, "stage": job.Stage, "done": job.Done, "total": job.Total,
			"speed": job.Speed, "log": append([]string(nil), job.Log...), "error": job.Error,
			"finished": job.Finished, "result": job.Result, "restart": job.Restart}, nil
	}))
	mux.HandleFunc("/api/sources", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return listSources(), nil
	}))
	mux.HandleFunc("/api/flavours", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		type fl struct {
			Flavour
			Last    *BuildInfo `json:"last"`
			LastALG *BuildInfo `json:"lastAlg"`
		}
		var out []fl
		for _, f := range flavours {
			out = append(out, fl{f, lastBuild(f.ID, false), lastBuild(f.ID, true)})
		}
		return out, nil
	}))
	mux.HandleFunc("/api/engines", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]any{"engines": listEngines(), "help": noEngineHelp()}, nil
	}))
	mux.HandleFunc("/api/build", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var req BuildRequest
		if err := readJSON(r, &req); err != nil {
			return nil, err
		}
		if err := req.validate(); err != nil {
			return nil, err
		}
		cancel, err := job.start("Building")
		if err != nil {
			return nil, err
		}
		go func() {
			iso, err := buildISO(req, cancel)
			job.finish(iso, err)
		}()
		return "started", nil
	}))
	mux.HandleFunc("/api/disks", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return listDisks()
	}))
	mux.HandleFunc("/api/browse", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := pickFile()
		return map[string]string{"path": p}, err
	}))
	mux.HandleFunc("/api/checkiso", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var req struct{ Path string }
		if err := readJSON(r, &req); err != nil {
			return nil, err
		}
		return checkLocalISO(req.Path)
	}))
	mux.HandleFunc("/api/prepare", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var req struct{ Source, Path string }
		if err := readJSON(r, &req); err != nil {
			return nil, err
		}
		cancel, err := job.start("Preparing")
		if err != nil {
			return nil, err
		}
		go func() {
			p, err := prepareImage(req.Source, req.Path, cancel)
			job.finish(p, err)
		}()
		return "started", nil
	}))
	mux.HandleFunc("/api/write", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var req struct{ Image, Disk, Confirm string }
		if err := readJSON(r, &req); err != nil {
			return nil, err
		}
		if req.Confirm != "ERASE" {
			return nil, errors.New("type ERASE to confirm")
		}
		info, err := os.Stat(req.Image)
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("image not found: %s", req.Image)
		}
		d, err := findDisk(req.Disk)
		if err != nil {
			return nil, err
		}
		if d.Size < info.Size() {
			return nil, fmt.Errorf("%s is smaller than the image", d.Name)
		}
		cancel, err := job.start("Writing")
		if err != nil {
			return nil, err
		}
		go func() {
			job.finish("", writeImage(req.Image, d, info.Size(), cancel))
		}()
		return "started", nil
	}))
	mux.HandleFunc("/api/helper", api(handleHelperReport))
	mux.HandleFunc("/api/update", api(handleUpdateStatus))
	mux.HandleFunc("/api/update/check", api(handleUpdateCheck))
	mux.HandleFunc("/api/update/settings", api(handleUpdateSettings))
	mux.HandleFunc("/api/update/install", api(handleUpdateInstall))
	mux.HandleFunc("/api/cancel", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		job.mu.Lock()
		defer job.mu.Unlock()
		if job.Running && job.cancel != nil {
			select {
			case <-job.cancel:
			default:
				close(job.cancel)
			}
		}
		return "ok", nil
	}))

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		log.Fatal(err)
	}
	serverAddr = ln.Addr().String()
	url := fmt.Sprintf("http://%s/?t=%s", serverAddr, token)
	fmt.Printf("ALG USB Builder %s\nOpen: %s\n", version, url)
	settingsMu.Lock()
	auto := settings.AutoCheck
	settingsMu.Unlock()
	if auto {
		go checkForUpdate()
	}

	if !*noBrowser || *handoff {
		if !*handoff {
			openWindow(url)
		}
		// Quit when the window has been closed for a while (and nothing is running).
		go func() {
			for range time.Tick(5 * time.Second) {
				lastSeenMu.Lock()
				idle := time.Since(lastSeen)
				lastSeenMu.Unlock()
				job.mu.Lock()
				running := job.Running
				job.mu.Unlock()
				if idle > 150*time.Second && !running {
					log.Print("window closed; exiting")
					os.Exit(0)
				}
			}
		}()
	}
	log.Fatal(http.Serve(ln, mux))
}

func cacheDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "alg-usb-builder")
}
