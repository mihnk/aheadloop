package server

import (
	"bytes"
	"strings"
	"sync"
	"testing"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
)

// logical storage quotas.

func blob(n int, fill byte) []byte { return bytes.Repeat([]byte{fill}, n) }

func (e *env) putObject(t *testing.T, s *engine.Session, b []byte) error {
	t.Helper()
	return e.alice.Put(bg, "/v2/objects/"+hexsha(b)+"?session="+s.ID, bytes.NewReader(b), int64(len(b)))
}

func storageOf(t *testing.T, e *env, scope string) int64 {
	t.Helper()
	var qs []QuotaView
	if err := e.admin.Do(bg, "GET", "/v1/org/quotas?scope="+scope, nil, &qs); err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if q.Scope == scope && q.Storage != nil {
			return q.Storage.OwnedBytes
		}
	}
	return 0
}

func TestProjectStorageQuotaRefusesUploads(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n"})
	if err := e.admin.Do(bg, "PUT", "/v1/org/quotas", QuotaInput{Scope: "project/p", Quota: engine.Quota{StorageMB: 1}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.putObject(t, e.s, blob(600<<10, 'a')); err != nil {
		t.Fatalf("first upload within the quota: %v", err)
	}
	err := e.putObject(t, e.s, blob(600<<10, 'b'))
	if apiCode(err) != protocol.CodeCapacity || !strings.Contains(err.Error(), "project/p") {
		t.Fatalf("an upload over the project quota: %v", err)
	}
	if e.c.srv.snaps.Objects().Has(hexsha(blob(600<<10, 'b'))) {
		t.Fatal("refused content was stored")
	}
	// Re-uploading owned content adds nothing and is accepted.
	if err := e.putObject(t, e.s, blob(600<<10, 'a')); err != nil {
		t.Fatalf("re-upload of owned content: %v", err)
	}
	if got := storageOf(t, e, "project/p"); got < 600<<10 || got > 700<<10 {
		t.Fatalf("logical usage %d", got)
	}
}

// Deduplicated content still counts for every project that owns it: a
// second project uploading the same bytes is charged for them.
func TestSharedContentCountsForEveryOwner(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n"})
	bob := e.c.client(e.c.issue(pki.RoleDeveloper, "bob", "q"))
	wsQ := e.c.workspace(strings.Replace(pipelineCfg, `"id": "p"`, `"id": "q"`, 1), map[string]string{"app.txt": "ok\n"})
	e.c.approve(e.admin, wsQ)
	sq := session(t, bob, wsQ, "agent-q")
	shared := blob(800<<10, 's')
	if err := e.putObject(t, e.s, shared); err != nil {
		t.Fatal(err)
	}
	if err := e.admin.Do(bg, "PUT", "/v1/org/quotas", QuotaInput{Scope: "project/q", Quota: engine.Quota{StorageMB: 1}}, nil); err != nil {
		t.Fatal(err)
	}
	put := func(b []byte) error {
		return bob.Put(bg, "/v2/objects/"+hexsha(b)+"?session="+sq.ID, bytes.NewReader(b), int64(len(b)))
	}
	if err := put(shared); err != nil {
		t.Fatalf("q uploads the shared content (within its quota): %v", err)
	}
	if err := put(blob(400<<10, 'q')); apiCode(err) != protocol.CodeCapacity {
		t.Fatalf("q exceeded its logical quota through physically shared content: %v", err)
	}
	if p, q := storageOf(t, e, "project/p"), storageOf(t, e, "project/q"); p < 800<<10 || q < 800<<10 {
		t.Fatalf("both owners are charged: p=%d q=%d", p, q)
	}
}

// Team and organization quotas apply across projects; concurrent uploads
// reserve before writing, so they never overshoot together.
func TestTeamQuotaAndConcurrentReservations(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n"})
	e.admin.Do(bg, "POST", "/v1/org/teams", TeamInput{Name: "core", Weight: 1}, nil)
	if err := e.admin.Do(bg, "POST", "/v1/org/projects/p/team", ProjectTeamInput{Team: "core"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.admin.Do(bg, "PUT", "/v1/org/quotas", QuotaInput{Scope: "team/core", Quota: engine.Quota{StorageMB: 2}}, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, refused := 0, 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := e.putObject(t, e.s, blob(500<<10, byte('A'+i)))
			mu.Lock()
			defer mu.Unlock()
			switch apiCode(err) {
			case "":
				ok++
			case protocol.CodeCapacity:
				refused++
			default:
				t.Errorf("upload: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok != 4 || refused != 4 {
		t.Fatalf("8 concurrent 500 KiB uploads against a 2 MiB team quota: %d accepted, %d refused (want 4/4)", ok, refused)
	}
	if got := storageOf(t, e, "team/core"); got > 2<<20 {
		t.Fatalf("team usage %d exceeds its quota", got)
	}
}

// Outputs over the quota are never published: the passed execution becomes
// an error, and nothing over the quota becomes owned.
func TestOutputsOverQuotaMakeTheCheckAnError(t *testing.T) {
	big := strings.Repeat("x", 600<<10) // the configuration (workspace) holds it too: ~600 KiB uploaded
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
	 "checks": [{"name": "build", "run": ["fake", "write=out/o.bin=` + big + `"], "outputs": [{"name": "o", "path": "out/o.bin", "max_mb": 4}]}]}`
	e := setup(t, cfg, map[string]string{"app.txt": "ok\n"})
	if err := e.admin.Do(bg, "PUT", "/v1/org/quotas", QuotaInput{Scope: "project/p", Quota: engine.Quota{StorageMB: 1}}, nil); err != nil {
		t.Fatal(err)
	}
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	cs := check(r, "build")
	if cs.Status != "error" || !strings.Contains(cs.Reason, "storage quota") {
		t.Fatalf("an output over the quota: %s %s", cs.Status, cs.Reason)
	}
	if r.Result == engine.ResultPassed {
		t.Fatal("false acceptance: a refused publication passed")
	}
	if got := storageOf(t, e, "project/p"); got > 1<<20 {
		t.Fatalf("usage %d exceeds the quota", got)
	}
}

// Object collection forgets ownership of removed content: logical usage
// counts only present objects.
func TestCollectedObjectsLeaveTheLogicalUsage(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n"})
	b := blob(300<<10, 'g')
	if err := e.putObject(t, e.s, b); err != nil {
		t.Fatal(err)
	}
	before := storageOf(t, e, "project/p")
	if _, err := e.c.srv.snaps.Objects().GC(func(mark func(string)) {}, 0, false); err != nil { // collect everything unreferenced
		t.Fatal(err)
	}
	e.c.srv.compactOwnership()
	if after := storageOf(t, e, "project/p"); after != before-int64(len(b)) {
		t.Fatalf("usage after collection: %d (before %d)", after, before)
	}
	if e.c.srv.acl.has("p", hexsha(b)) {
		t.Fatal("ownership of a removed object kept")
	}
}

// A project's stored reusable results stay within its Results quota: the
// least recently used are evicted (a later identical check executes again).
func TestResultRecordQuotaEvictsOldest(t *testing.T) {
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
	 "checks": [{"name": "a", "run": ["fake", "pass"], "reuse": "result", "inputs": ["app.txt"]},
	            {"name": "b", "run": ["fake", "pass"], "reuse": "result", "inputs": ["app.txt"]},
	            {"name": "c", "run": ["fake", "pass"], "reuse": "result", "inputs": ["app.txt"]}]}`
	e := setup(t, cfg, map[string]string{"app.txt": "ok\n"})
	if err := e.admin.Do(bg, "PUT", "/v1/org/quotas", QuotaInput{Scope: "project/p", Quota: engine.Quota{Results: 2}}, nil); err != nil {
		t.Fatal(err)
	}
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r.Result != engine.ResultPassed {
		t.Fatalf("%s", mustJSON(r.Checks))
	}
	if n := e.c.srv.eng.StoredResults("p"); n != 2 {
		t.Fatalf("stored results %d, quota 2", n)
	}
}
