package dictionary

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MidNight91119/signstream-api-go/internal/contract"
)

func TestReloadsWhenFileChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dictionary.json")
	os.WriteFile(path, []byte(`{"lang":"ASL","signs":{"NAME":"a","HELLO":"b"}}`), 0o644)
	d := New(path)
	if got := d.Signs(contract.ASL); len(got) != 2 || got[0] != "HELLO" {
		t.Fatalf("got %v", got)
	}
	if got := d.Signs(contract.ISL); len(got) != 0 {
		t.Fatalf("ISL got %v", got)
	}
	os.WriteFile(path, []byte(`{"lang":"ASL","signs":{"DOG":"a"}}`), 0o644)
	later := time.Now().Add(time.Second)
	os.Chtimes(path, later, later)
	if got := d.Signs(contract.ASL); len(got) != 1 || got[0] != "DOG" {
		t.Fatalf("not reloaded: %v", got)
	}
	if got := New(filepath.Join(t.TempDir(), "missing.json")).Signs(contract.ASL); got == nil || len(got) != 0 {
		t.Fatal("missing file must be an empty list")
	}
}
