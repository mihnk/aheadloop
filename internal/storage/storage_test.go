package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type rec struct{ A int }

func TestPutGetListDelete(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "req_0123456789abcdef01234567"
	if err := s.Put(Requests, id, rec{7}); err != nil {
		t.Fatal(err)
	}
	var r rec
	if err := s.Get(Requests, id, &r); err != nil || r.A != 7 {
		t.Fatal(r, err)
	}
	s.Checkpoint() // record files are the journal's checkpoint
	fi, _ := os.Stat(filepath.Join(s.Dir, Requests, id+".json"))
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("record readable by others: %v", fi.Mode())
	}
	// Corrupt and leftover temp files must not abort listing.
	os.WriteFile(filepath.Join(s.Dir, Requests, "req_ffffffffffffffffffffffff.json"), []byte("{trunc"), 0o600)
	os.WriteFile(filepath.Join(s.Dir, Requests, ".tmp-123"), []byte("x"), 0o600)
	n, bad := 0, 0
	err = s.List(Requests, func(id string, raw []byte) error {
		var r rec
		n++
		return json.Unmarshal(raw, &r)
	}, func(string, error) { bad++ })
	if err != nil || n != 1 || bad != 1 {
		t.Fatalf("n=%d bad=%d err=%v", n, bad, err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, Requests, ".tmp-123")); err == nil {
		t.Fatal("temp file not removed")
	}
	s.Delete(Requests, id)
	if err := s.Get(Requests, id, &r); err == nil {
		t.Fatal("deleted record still readable")
	}
}

func TestRejectsTraversal(t *testing.T) {
	s, _ := Open(t.TempDir())
	for _, id := range []string{"../x", "req_../../etc", "", "req_0123"} {
		if err := s.Put(Requests, id, rec{}); err == nil {
			t.Fatalf("accepted id %q", id)
		}
	}
	if err := s.Put("../kind", "req_0123456789abcdef01234567", rec{}); err == nil {
		t.Fatal("accepted kind")
	}
}
