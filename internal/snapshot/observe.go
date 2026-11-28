package snapshot

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Observer hashes live workspaces for observers such as the web console.
// It keeps the stat data and digest of every file from the previous
// observation and re-reads only files whose size, modification time or
// mode changed, or that were modified within RacyWindow of that
// observation (whose mtime cannot prove they did not change again).
//
// The result is a stat-validated observation, not proof: a change that
// preserves size, mode and modification time is not detected. It must
// never decide a gate. Explicit gate evaluations, completion boundaries and
// captures always read every file (Hash, Store.Capture).
type Observer struct {
	mu   sync.Mutex
	byWS map[string]*observation
	max  int
}

// RacyWindow: a file modified this close to (or after) an observation is
// re-read next time, because a later change within the timestamp's
// granularity would leave its stat data unchanged.
const RacyWindow = 2 * time.Second

type observation struct {
	at    time.Time
	files map[string]obsFile
	used  time.Time
}

type obsFile struct {
	st     fileStat
	digest string
}

// digest returns the prior digest for rel when its stat data is unchanged
// and it was not racy at the prior observation. A nil observation never
// matches.
func (o *observation) digest(rel string, st fileStat) (string, bool) {
	if o == nil {
		return "", false
	}
	f, ok := o.files[rel]
	if !ok || f.st.size != st.size || f.st.mode != st.mode || !f.st.mtime.Equal(st.mtime) || !st.mtime.Before(o.at.Add(-RacyWindow)) {
		return "", false
	}
	// change time, inode and device must match too (a write that
	// restores the modification time still changes ctime; a replaced file
	// has another inode); an unavailable ctime never matches.
	if st.ctime.IsZero() || !f.st.ctime.Equal(st.ctime) || f.st.ino != st.ino || f.st.dev != st.dev {
		return "", false
	}
	return f.digest, true
}

// NewObserver keeps observations for at most max workspaces.
func NewObserver(max int) *Observer {
	if max <= 0 {
		max = 64
	}
	return &Observer{byWS: map[string]*observation{}, max: max}
}

// Observation is a stat-validated hash of a live workspace.
type Observation struct {
	Hash     string    `json:"hash"`
	Files    int       `json:"files"`
	Rehashed int       `json:"rehashed"` // files read (the rest reused their prior digest)
	At       time.Time `json:"at"`
	Basis    string    `json:"basis"` // "stat-validated" | "full" (first observation)
	Manifest Manifest  `json:"-"`
}

// Observe returns the workspace's identity, reading only files that may
// have changed since the previous observation of the same workspace and
// options. Options are part of the key: a different exclusion set is a
// different observation.
func (ob *Observer) Observe(ctx context.Context, ws string, o Options) (Observation, error) {
	key := ws + "\x00" + optsKey(o)
	ob.mu.Lock()
	prior := ob.byWS[key]
	ob.mu.Unlock()
	at := time.Now()
	m, stats, rehashed, err := scan(ctx, ws, o, prior)
	if err != nil {
		return Observation{}, err
	}
	next := &observation{at: at, used: at, files: make(map[string]obsFile, len(stats))}
	for _, e := range m.Entries {
		if e.Type == "file" {
			next.files[e.Path] = obsFile{st: stats[e.Path], digest: e.Digest}
		}
	}
	ob.mu.Lock()
	if len(ob.byWS) >= ob.max {
		var oldest string
		var t time.Time
		for k, v := range ob.byWS {
			if oldest == "" || v.used.Before(t) {
				oldest, t = k, v.used
			}
		}
		delete(ob.byWS, oldest)
	}
	ob.byWS[key] = next
	ob.mu.Unlock()
	basis := "stat-validated"
	if prior == nil {
		basis = "full"
	}
	return Observation{Hash: m.Hash(), Files: len(m.Entries), Rehashed: rehashed, At: at.UTC(), Basis: basis, Manifest: m}, nil
}

func optsKey(o Options) string {
	return fmt.Sprintf("%q|%d|%d|%d|%v", o.Exclude, o.MaxFile, o.MaxTotal, o.MaxFiles, o.NoGit)
}

// ---------- persistent index (remote clients) ----------

type indexFile struct {
	Version int                  `json:"version"`
	Opts    string               `json:"opts"`
	At      time.Time            `json:"at"`
	Files   map[string]indexStat `json:"files"`
}

type indexStat struct {
	Size   int64       `json:"s"`
	MTime  int64       `json:"m"`
	Mode   fs.FileMode `json:"p"`
	CTime  int64       `json:"c"`
	Ino    uint64      `json:"i"`
	Dev    uint64      `json:"d"`
	Digest string      `json:"h"`
}

// HashIndexed is Hash with a persistent index of earlier digests (an
// optimization hint): a file whose size, mode, modification and change
// times, inode and device are unchanged, and were not changed within the
// racy window before the index was written, reuses its recorded digest
// instead of being read. Everything else is read and hashed. The index is
// rewritten (0600) after the scan. It reports how many files were read.
func HashIndexed(ctx context.Context, ws string, o Options, index string) (string, Manifest, int, error) {
	key := optsKey(o)
	var prior *observation
	if b, err := os.ReadFile(index); err == nil {
		var f indexFile
		if json.Unmarshal(b, &f) == nil && f.Version == 1 && f.Opts == key {
			prior = &observation{at: f.At, files: make(map[string]obsFile, len(f.Files))}
			for p, x := range f.Files {
				prior.files[p] = obsFile{digest: x.Digest, st: fileStat{size: x.Size, mtime: time.Unix(0, x.MTime), mode: x.Mode,
					ctime: time.Unix(0, x.CTime), ino: x.Ino, dev: x.Dev}}
			}
		}
	}
	at := time.Now()
	m, stats, rehashed, err := scan(ctx, ws, o, prior)
	if err != nil {
		return "", Manifest{}, 0, err
	}
	out := indexFile{Version: 1, Opts: key, At: at, Files: make(map[string]indexStat, len(stats))}
	for _, e := range m.Entries {
		if e.Type == "file" {
			st := stats[e.Path]
			out.Files[e.Path] = indexStat{Size: st.size, MTime: st.mtime.UnixNano(), Mode: st.mode, CTime: st.ctime.UnixNano(), Ino: st.ino, Dev: st.dev, Digest: e.Digest}
		}
	}
	if b, err := json.Marshal(out); err == nil {
		os.MkdirAll(filepath.Dir(index), 0o700)
		tmp := index + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			os.Rename(tmp, index)
		}
	}
	return m.Hash(), m, rehashed, nil
}
