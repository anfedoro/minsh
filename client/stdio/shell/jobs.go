package shell

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"minsh/client/internal/fssecure"
)

const retention = 24 * time.Hour
const maxJobs = 1000
const maxJobBytes = 128 << 20
const maxJobRecord = maxOutput + 65536

type job struct {
	ID, Owner, Target, Operation, Status, Diagnostic string
	Policy                                           [32]byte
	Finished                                         time.Time
	Result                                           *result `json:",omitempty"`
	cancel                                           context.CancelFunc
	size                                             int
}

func (a *job) expired() bool {
	return !a.Finished.IsZero() && time.Since(a.Finished) >= retention
}

type jobs struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	dir     string
	policy  [32]byte
	records map[string]*job
	stop    chan struct{}
	lock    *os.File
}

func openJobs(dir string, policy [32]byte) (*jobs, error) {
	if err := fssecure.PreparePrivateDir(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockJobs(f); err != nil {
		f.Close()
		return nil, err
	}
	j := &jobs{dir: dir, policy: policy, records: map[string]*job{}, stop: make(chan struct{}), lock: f}
	files, err := os.ReadDir(dir)
	if err != nil {
		f.Close()
		return nil, err
	}
	for _, d := range files {
		if !strings.HasSuffix(d.Name(), ".json") || !d.Type().IsRegular() {
			continue
		}
		info, e := d.Info()
		if e != nil || info.Size() > maxJobRecord {
			continue
		}
		b, e := os.ReadFile(filepath.Join(dir, d.Name()))
		var a job
		if e != nil || json.Unmarshal(b, &a) != nil || a.ID+".json" != d.Name() {
			continue
		}
		a.size = len(b)
		if a.Finished.IsZero() {
			a.Status = "interrupted"
			a.Diagnostic = "Outcome unknown after restart"
			a.Finished = time.Now()
			if err = j.persist(&a); err != nil {
				f.Close()
				return nil, err
			}
		}
		j.records[a.ID] = &a
	}
	j.expire()
	j.wg.Add(1)
	go func() {
		defer j.wg.Done()
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-j.stop:
				return
			case <-t.C:
				j.mu.Lock()
				j.expire()
				j.mu.Unlock()
			}
		}
	}()
	return j, nil
}

func (j *jobs) close() {
	close(j.stop)
	j.mu.Lock()
	for _, a := range j.records {
		if a.cancel != nil {
			a.cancel()
		}
	}
	j.mu.Unlock()
	j.wg.Wait()
	j.lock.Close()
}
func (j *jobs) expire() {
	for id, a := range j.records {
		if a.expired() {
			if err := os.Remove(filepath.Join(j.dir, id+".json")); err != nil && !os.IsNotExist(err) {
				// Retry on the next sweep. Keep the disk reservation, never the payload.
				*a = job{Finished: a.Finished, size: a.size}
				continue
			}
			delete(j.records, id)
		}
	}
}
func (j *jobs) persist(a *job) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if err = fssecure.WritePrivateFile(filepath.Join(j.dir, a.ID+".json"), b); err != nil {
		return err
	}
	a.size = len(b)
	return nil
}

func (j *jobs) start(who, host string, c command, run operation) (*result, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.expire()
	active, used := 0, 0
	for _, a := range j.records {
		used += a.size
		if a.cancel != nil {
			active++
		}
	}
	if active >= 4 || len(j.records) >= maxJobs || used+(active+1)*maxJobRecord > maxJobBytes {
		return nil, limit
	}
	id, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, unavailable
	}
	a := &job{ID: id.String(), Owner: who, Target: c.target, Operation: c.op, Status: "queued", Policy: j.policy}
	if err := j.persist(a); err != nil {
		return nil, unavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	a.cancel = cancel
	j.records[a.ID] = a
	j.wg.Add(1)
	go func() {
		defer j.wg.Done()
		defer cancel()
		j.mu.Lock()
		if ctx.Err() != nil {
			a.Status = "cancelled"
			a.cancel = nil
			a.Finished = time.Now()
			j.persist(a)
			j.mu.Unlock()
			return
		}
		a.Status = "running"
		j.mu.Unlock()
		r, e := run(ctx)
		j.mu.Lock()
		defer j.mu.Unlock()
		a.cancel = nil
		a.Finished = time.Now()
		switch {
		case ctx.Err() != nil:
			a.Status = "interrupted"
			a.Diagnostic = "Stopped waiting; outcome unconfirmed"
		case e == unknownOutcome:
			a.Status = "interrupted"
			a.Diagnostic = e.Error()
		case e != nil:
			a.Status = "failed"
			a.Diagnostic = e.Error()
		case r.IsError:
			a.Status = "failed"
			a.Result = r
			a.Diagnostic = "Operation failed"
		default:
			a.Status = "succeeded"
			a.Result = r
		}
		if j.persist(a) != nil {
			a.Status = "interrupted"
			a.Result = nil
			a.Diagnostic = "Could not persist result"
		}
	}()
	p := "/" + host + "/proc/" + a.ID
	return text("[1] "+a.ID+" "+p, object{"pid": a.ID, "path": p}), nil
}
func (j *jobs) allowed(who, id string) *job {
	a := j.records[id]
	if a == nil || a.Owner == "" || a.Owner != who || a.Policy != j.policy || a.expired() {
		return nil
	}
	return a
}
func (j *jobs) list(who, dir string, p []string) ([]node, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.expire()
	var entries []node
	if len(p) == 2 {
		for id, a := range j.records {
			if j.allowed(who, id) != nil {
				entries = append(entries, entry(dir, id, "job", a.Status))
			}
		}
		return entries, nil
	}
	if len(p) != 3 || j.allowed(who, p[2]) == nil {
		return nil, unavailable
	}
	for _, name := range []string{"status", "progress", "result", "stderr"} {
		entries = append(entries, entry(dir, name, "file", ""))
	}
	return entries, nil
}
func (j *jobs) read(who string, p []string) (*result, error) {
	if len(p) != 4 {
		return nil, unavailable
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.expire()
	a := j.allowed(who, p[2])
	if a == nil {
		return nil, unavailable
	}
	switch p[3] {
	case "status":
		return structured(object{"pid": a.ID, "status": a.Status, "target": a.Target, "operation": a.Operation}), nil
	case "progress":
		return structured(object{"status": a.Status}), nil
	case "stderr":
		return text(a.Diagnostic, nil), nil
	case "result":
		if a.Result != nil {
			return a.Result, nil
		}
		return nil, fmt.Errorf("no result (status: %s)", a.Status)
	}
	return nil, unavailable
}
func (j *jobs) kill(who string, p []string) (*result, error) {
	if len(p) != 3 || p[1] != "proc" {
		return nil, unavailable
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.expire()
	a := j.allowed(who, p[2])
	if a == nil || a.cancel == nil {
		return nil, unavailable
	}
	a.Status = "cancellation_requested"
	a.cancel()
	return structured(object{"status": a.Status}), nil
}

// Validate the original source outside the jobs lock. The policy digest
// already covers all local actions, exclusions and allowlists. Recheck
// object availability, including removal from a live tool catalog.
func (e *Engine) jobVisible(ctx context.Context, who, id string, snapshots map[*service]*catalog) bool {
	j := e.jobs
	j.mu.Lock()
	a := j.allowed(who, id)
	if a == nil {
		j.mu.Unlock()
		return false
	}
	target := a.Target
	j.mu.Unlock()
	p := strings.Split(strings.TrimPrefix(target, "/"), "/")
	if len(p) == 0 || p[0] != e.host {
		return false
	}
	if len(p) == 1 || p[1] == "AGENTS.md" {
		return true
	}
	v := e.volumes[p[1]]
	if v == nil {
		return false
	}
	if v.fs != nil {
		rel := relative(p)
		if v.Excluded(rel) {
			return false
		}
		_, err := v.fs.Metadata(rel)
		return err == nil
	}
	if len(p) == 4 && p[2] == "bin" {
		cat, ok := snapshots[v.svc]
		if !ok {
			cat, _ = v.svc.snapshot(ctx)
			snapshots[v.svc] = cat
		}
		return v.tool(p[3]) && cat != nil && cat.tools[p[3]] != nil
	}
	return true
}

// HasActiveJobs is checked with foreground admission paused for a client update.
func (e *Engine) HasActiveJobs() bool {
	j := e.jobs
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, a := range j.records {
		if a.cancel != nil {
			return true
		}
	}
	return false
}
