package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

type Disk struct {
	ID        string `json:"id"`   // /dev/sdb, or the Windows disk number
	Name      string `json:"name"` // what the user sees: /dev/sdb or "Disk 2"
	Model     string `json:"model"`
	Size      int64  `json:"size"`
	Bus       string `json:"bus"`
	Usable    bool   `json:"usable"`
	Reason    string `json:"reason"` // why not usable
	Mounts    string `json:"mounts"`
	devPath   string // \\.\PhysicalDrive2 or /dev/sdb
	partPaths []string
}

func findDisk(id string) (*Disk, error) {
	ds, err := listDisks()
	if err != nil {
		return nil, err
	}
	for i := range ds {
		if ds[i].ID == id {
			if !ds[i].Usable {
				return nil, fmt.Errorf("%s can't be used: %s", ds[i].Name, ds[i].Reason)
			}
			return &ds[i], nil
		}
	}
	return nil, fmt.Errorf("disk %s is no longer connected", id)
}

// ---------- the elevated helper ----------
// The UI never runs with admin rights. To write, it starts this same program with
// --write-helper through pkexec (Linux) or UAC (Windows). The helper re-checks the disk,
// writes and verifies, and reports progress to the UI over its local API.

var (
	hReport = flag.String("report", "", "internal")
	hToken  = flag.String("token", "", "internal")
)

type report struct {
	Stage string `json:"stage,omitempty"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Log   string `json:"log,omitempty"`
	Error string `json:"error,omitempty"`
	Final bool   `json:"final"`
}

type reporter struct {
	cancel atomic.Bool
	last   time.Time
}

func (r *reporter) send(rep report, force bool) {
	if !force && time.Since(r.last) < 300*time.Millisecond {
		return
	}
	r.last = time.Now()
	if *hReport == "" {
		b, _ := json.Marshal(rep)
		fmt.Println(string(b))
		return
	}
	b, _ := json.Marshal(rep)
	req, _ := http.NewRequest("POST", *hReport+"/api/helper", bytes.NewReader(b))
	req.Header.Set("X-Token", *hToken)
	req.Header.Set("Content-Type", "application/json")
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var ans struct{ Cancel bool }
	json.NewDecoder(resp.Body).Decode(&ans)
	if ans.Cancel {
		r.cancel.Store(true)
	}
}

func runWriteHelper(isoPath, devID string) int {
	r := &reporter{}
	fail := func(err error) int {
		r.send(report{Error: err.Error(), Final: true}, true)
		return 1
	}
	logf := func(f string, a ...any) { r.send(report{Log: fmt.Sprintf(f, a...)}, true) }

	in, err := os.Open(isoPath)
	if err != nil {
		return fail(err)
	}
	defer in.Close()
	st, _ := in.Stat()
	size := st.Size()

	d, err := findDisk(devID) // re-checked with admin rights
	if err != nil {
		return fail(err)
	}
	if d.Size < size {
		return fail(fmt.Errorf("%s is smaller than the image", d.Name))
	}
	logf("Preparing %s (%s, %s)", d.Name, d.Model, human(d.Size))
	out, err := openDiskForWriting(d, logf)
	if err != nil {
		return fail(err)
	}
	defer out.Close()

	// Write in 4 MiB blocks; the last block is padded to 4 KiB so 4Kn sticks accept it.
	const bs = 4 << 20
	buf := make([]byte, bs)
	var done int64
	r.send(report{Stage: "Writing " + st.Name() + " to " + d.Name, Total: size}, true)
	for done < size {
		if r.cancel.Load() {
			return fail(errors.New("cancelled: the stick is incomplete and won't boot; write it again or reformat it"))
		}
		n, err := io.ReadFull(in, buf)
		if err != nil && err != io.ErrUnexpectedEOF {
			return fail(err)
		}
		w := n
		if rem := w % 4096; rem != 0 {
			for i := n; i < n+4096-rem; i++ {
				buf[i] = 0
			}
			w += 4096 - rem
		}
		if _, err := out.WriteAt(buf[:w], done); err != nil {
			return fail(fmt.Errorf("writing at %s: %v", human(done), err))
		}
		done += int64(n)
		r.send(report{Stage: "Writing " + st.Name() + " to " + d.Name, Done: done, Total: size}, false)
	}
	r.send(report{Stage: "Flushing to the stick", Done: size, Total: size}, true)
	if err := out.Sync(); err != nil {
		return fail(err)
	}
	dropCaches(out)

	// Read back and compare.
	in.Seek(0, io.SeekStart)
	a, b := make([]byte, bs), make([]byte, bs)
	var checked int64
	for checked < size {
		if r.cancel.Load() {
			return fail(errors.New("verification cancelled; the stick was written but not checked"))
		}
		n, err := io.ReadFull(in, a)
		if err != nil && err != io.ErrUnexpectedEOF {
			return fail(err)
		}
		rn := n
		if rem := rn % 4096; rem != 0 {
			rn += 4096 - rem
		}
		if _, err := out.ReadAt(b[:rn], checked); err != nil && err != io.EOF {
			return fail(fmt.Errorf("reading back at %s: %v", human(checked), err))
		}
		if !bytes.Equal(a[:n], b[:n]) {
			return fail(fmt.Errorf("verification failed at %s: the stick doesn't hold what was written (faulty or fake-capacity stick?)", human(checked)))
		}
		checked += int64(n)
		r.send(report{Stage: "Verifying", Done: checked, Total: size}, false)
	}
	out.Close()
	afterWrite(d, logf)
	r.send(report{Stage: "Done", Done: size, Total: size, Log: d.Name + " is ready: it holds " + st.Name() + " and was verified.", Final: true}, true)
	return 0
}

// ---------- UI side: receive helper reports ----------

var helperFinal = make(chan report, 1)

func handleHelperReport(w http.ResponseWriter, r *http.Request) (any, error) {
	var rep report
	if err := readJSON(r, &rep); err != nil {
		return nil, err
	}
	if rep.Log != "" {
		job.logf("%s", rep.Log)
	}
	if rep.Stage != "" {
		job.mu.Lock()
		changed := job.Stage != rep.Stage
		job.mu.Unlock()
		if changed {
			job.setStage(rep.Stage, rep.Total)
		}
	}
	if rep.Total > 0 {
		job.progress(rep.Done)
	}
	if rep.Final {
		select {
		case helperFinal <- rep:
		default:
		}
	}
	return map[string]bool{"cancel": job.cancelled()}, nil
}

// waitHelper waits for the helper's final report, or for it to exit without one.
func waitHelper(exited <-chan error) error {
	for {
		select {
		case rep := <-helperFinal:
			if rep.Error != "" {
				return errors.New(rep.Error)
			}
			return nil
		case err := <-exited:
			select {
			case rep := <-helperFinal:
				if rep.Error != "" {
					return errors.New(rep.Error)
				}
				return nil
			case <-time.After(2 * time.Second):
			}
			if err != nil {
				return err
			}
			return errors.New("the writer stopped without reporting a result")
		}
	}
}

func drainHelper() {
	select {
	case <-helperFinal:
	default:
	}
}

func cleanModel(s string) string { return strings.Join(strings.Fields(s), " ") }
