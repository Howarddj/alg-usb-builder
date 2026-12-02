package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type Edition struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Repo string `json:"repo"`
}

var editions = []Edition{
	{"alg-plasma", "ALG Plasma (KDE)", "Howarddj/alg-plasma"},
	{"alg-gnome", "ALG GNOME", "Howarddj/alg-gnome"},
	{"alg-xfce", "ALG Xfce", "Howarddj/alg-xfce"},
}

var archMirror = envOr("ALG_ARCH_MIRROR", "https://geo.mirror.pkgbuild.com/iso/latest/")
var githubAPI = envOr("ALG_GITHUB_API", "https://api.github.com")

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

var client = &http.Client{Timeout: 0, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment,
	ResponseHeaderTimeout: 60 * time.Second, IdleConnTimeout: 90 * time.Second}}

// A Source is something the UI can offer in step 1.
type Source struct {
	ID      string `json:"id"` // "arch", "release:alg-plasma", "build:alg-plasma"
	Title   string `json:"title"`
	Version string `json:"version"` // e.g. 2026.12.01
	Size    int64  `json:"size"`
	Note    string `json:"note"`
	OK      bool   `json:"ok"`
	Cached  string `json:"cached"` // path if already downloaded and verified
}

type file struct {
	Name string
	URL  string
	Size int64
}

type plan struct {
	Name   string // final ISO file name
	Parts  []file // one, or several to be joined
	SHA256 string
}

// ---------- official Arch Linux ISO ----------

func archPlan() (*plan, error) {
	resp, err := client.Get(archMirror + "sha256sums.txt")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Arch mirror: %s", resp.Status)
	}
	re := regexp.MustCompile(`^([0-9a-f]{64})\s+\*?(archlinux-\d{4}\.\d{2}\.\d{2}-x86_64\.iso)$`)
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if m := re.FindStringSubmatch(strings.TrimSpace(sc.Text())); m != nil {
			p := &plan{Name: m[2], SHA256: m[1], Parts: []file{{Name: m[2], URL: archMirror + m[2]}}}
			if h, err := client.Head(archMirror + m[2]); err == nil {
				p.Parts[0].Size = h.ContentLength
				h.Body.Close()
			}
			return p, nil
		}
	}
	return nil, errors.New("no ISO listed in the Arch mirror's sha256sums.txt")
}

// ---------- ALG edition from the fork's GitHub releases ----------

func releasePlan(ed Edition) (*plan, error) {
	req, _ := http.NewRequest("GET", githubAPI+"/repos/"+ed.Repo+"/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return nil, fmt.Errorf("no ISO published yet in %s (run its Build ISO workflow)", ed.Repo)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub: %s", resp.Status)
	}
	var rel struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, err
	}
	p := &plan{}
	var shaURL string
	for _, a := range rel.Assets {
		switch {
		case strings.HasSuffix(a.Name, ".iso.sha256"):
			shaURL = a.URL
			p.Name = strings.TrimSuffix(a.Name, ".sha256")
		case strings.HasSuffix(a.Name, ".iso") || strings.Contains(a.Name, ".iso.part"):
			p.Parts = append(p.Parts, file{a.Name, a.URL, a.Size})
		}
	}
	if len(p.Parts) == 0 || shaURL == "" {
		return nil, fmt.Errorf("the latest release of %s has no ISO and checksum", ed.Repo)
	}
	sort.Slice(p.Parts, func(i, j int) bool { return p.Parts[i].Name < p.Parts[j].Name })
	r2, err := client.Get(shaURL)
	if err != nil {
		return nil, err
	}
	defer r2.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r2.Body, 4096))
	f := strings.Fields(string(b))
	if len(f) == 0 || len(f[0]) != 64 {
		return nil, errors.New("bad checksum file in the release")
	}
	p.SHA256 = f[0]
	return p, nil
}

func (p *plan) size() (n int64) {
	for _, f := range p.Parts {
		n += f.Size
	}
	return
}

var versionRe = regexp.MustCompile(`\d{4}\.\d{2}(\.\d{2})?`)

func listSources() []Source {
	var out []Source
	s := Source{ID: "arch", Title: "Arch Linux (official installer)"}
	if p, err := archPlan(); err != nil {
		s.Note = err.Error()
	} else {
		s.OK, s.Version, s.Size = true, versionRe.FindString(p.Name), p.size()
		s.Note = "Latest monthly release, from the official Arch mirror. Text-mode installer (archinstall)."
		s.Cached = cachedVerified(p)
	}
	out = append(out, s)
	for _, ed := range editions {
		s := Source{ID: "release:" + ed.ID, Title: ed.Name}
		if p, err := releasePlan(ed); err != nil {
			s.Note = err.Error()
		} else {
			s.OK, s.Version, s.Size = true, versionRe.FindString(p.Name), p.size()
			s.Note = "Live desktop with the Calamares installer, built from github.com/" + ed.Repo + "."
			s.Cached = cachedVerified(p)
		}
		out = append(out, s)
	}
	if canBuildLocally() {
		for _, ed := range editions {
			out = append(out, Source{ID: "build:" + ed.ID, Title: "Build " + ed.Name + " on this computer", OK: true,
				Note: "Builds the ISO here with today's Arch packages (needs about 15 GB free and your password)."})
		}
	}
	out = append(out, Source{ID: "local", Title: "An ISO file on this computer", OK: true})
	return out
}

// cachedVerified returns the cached ISO's path if it exists and a checksum was recorded for it.
func cachedVerified(p *plan) string {
	iso := filepath.Join(cacheDir(), p.Name)
	if b, err := os.ReadFile(iso + ".verified"); err == nil && strings.TrimSpace(string(b)) == p.SHA256 {
		if _, err := os.Stat(iso); err == nil {
			return iso
		}
	}
	return ""
}

func prepareImage(source, path string, cancel chan struct{}) (string, error) {
	switch {
	case source == "local":
		r, err := checkLocalISO(path)
		if err != nil {
			return "", err
		}
		job.logf("Using %s (%s)", path, human(r["size"].(int64)))
		return path, nil
	case source == "arch":
		p, err := archPlan()
		if err != nil {
			return "", err
		}
		return download(p, cancel)
	case strings.HasPrefix(source, "release:"):
		for _, ed := range editions {
			if source == "release:"+ed.ID {
				p, err := releasePlan(ed)
				if err != nil {
					return "", err
				}
				return download(p, cancel)
			}
		}
	case strings.HasPrefix(source, "build:"):
		for _, ed := range editions {
			if source == "build:"+ed.ID {
				return buildLocally(ed, cancel)
			}
		}
	}
	return "", fmt.Errorf("unknown source %q", source)
}

func checkLocalISO(path string) (map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("not a file")
	}
	// ISO 9660 has "CD001" at offset 32769; hybrid USB images also have an MBR signature.
	buf := make([]byte, 5)
	if _, err := f.ReadAt(buf, 32769); err != nil || string(buf) != "CD001" {
		return nil, errors.New("this doesn't look like an ISO image")
	}
	return map[string]any{"size": st.Size(), "name": filepath.Base(path)}, nil
}

// download fetches the plan's parts into the cache (resuming partial files), joins them and verifies the SHA-256.
func download(p *plan, cancel chan struct{}) (string, error) {
	dir := cacheDir()
	os.MkdirAll(dir, 0o755)
	iso := filepath.Join(dir, p.Name)
	if c := cachedVerified(p); c != "" {
		job.logf("Already downloaded and verified: %s", c)
		return c, nil
	}
	total := p.size()
	job.setStage("Downloading "+p.Name, total)
	var done int64
	for _, part := range p.Parts {
		dst := filepath.Join(dir, part.Name+".partial")
		if len(p.Parts) == 1 {
			dst = iso + ".partial"
		}
		n, err := fetch(part, dst, done, cancel)
		if err != nil {
			return "", err
		}
		done += n
	}
	if len(p.Parts) > 1 {
		job.setStage("Joining the parts", 0)
		out, err := os.Create(iso + ".partial")
		if err != nil {
			return "", err
		}
		for _, part := range p.Parts {
			in, err := os.Open(filepath.Join(dir, part.Name+".partial"))
			if err != nil {
				out.Close()
				return "", err
			}
			_, err = io.Copy(out, in)
			in.Close()
			if err != nil {
				out.Close()
				return "", err
			}
		}
		if err := out.Close(); err != nil {
			return "", err
		}
		for _, part := range p.Parts {
			os.Remove(filepath.Join(dir, part.Name+".partial"))
		}
	}
	sum, err := sha256File(iso+".partial", cancel)
	if err != nil {
		return "", err
	}
	if sum != p.SHA256 {
		os.Remove(iso + ".partial")
		return "", fmt.Errorf("checksum mismatch (got %s, expected %s); the download was deleted, try again", sum[:12], p.SHA256[:12])
	}
	job.logf("SHA-256 OK: %s", sum)
	if err := os.Rename(iso+".partial", iso); err != nil {
		return "", err
	}
	os.WriteFile(iso+".verified", []byte(sum+"\n"), 0o644)
	return iso, nil
}

func fetch(f file, dst string, base int64, cancel chan struct{}) (int64, error) {
	for attempt := 1; ; attempt++ {
		n, err := fetchOnce(f, dst, base, cancel)
		if err == nil || err == errCancelled || attempt >= 5 {
			return n, err
		}
		job.logf("Download interrupted (%v); resuming in %ds", err, attempt*3)
		time.Sleep(time.Duration(attempt*3) * time.Second)
	}
}

func fetchOnce(f file, dst string, base int64, cancel chan struct{}) (int64, error) {
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	have, _ := out.Seek(0, io.SeekEnd)
	if f.Size > 0 && have == f.Size {
		job.progress(base + have)
		return have, nil
	}
	req, _ := http.NewRequest("GET", f.URL, nil)
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := client.Do(req)
	if err != nil {
		return have, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 206:
	case resp.StatusCode == 200:
		if have > 0 { // server ignored the range: start over
			out.Truncate(0)
			out.Seek(0, io.SeekStart)
			have = 0
		}
	case resp.StatusCode == 416 && f.Size > 0 && have >= f.Size:
		return have, nil
	default:
		return have, fmt.Errorf("%s: %s", f.Name, resp.Status)
	}
	if have > 0 {
		job.logf("Resuming %s at %s", f.Name, human(have))
	}
	buf := make([]byte, 1<<20)
	for {
		if job.cancelled() {
			return have, errCancelled
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				return have, err
			}
			have += int64(n)
			job.progress(base + have)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return have, rerr
		}
	}
	if f.Size > 0 && have != f.Size {
		return have, fmt.Errorf("%s: got %d of %d bytes", f.Name, have, f.Size)
	}
	return have, nil
}

func sha256File(path string, cancel chan struct{}) (string, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	st, _ := in.Stat()
	job.setStage("Checking the SHA-256 checksum", st.Size())
	h := sha256.New()
	buf := make([]byte, 4<<20)
	var done int64
	for {
		if job.cancelled() {
			return "", errCancelled
		}
		n, err := in.Read(buf)
		h.Write(buf[:n])
		done += int64(n)
		job.progress(done)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func human(n int64) string {
	f := float64(n)
	for _, u := range []string{"B", "KB", "MB", "GB", "TB"} {
		if f < 1000 || u == "TB" {
			if u == "B" {
				return fmt.Sprintf("%d B", n)
			}
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1000
	}
	return ""
}
