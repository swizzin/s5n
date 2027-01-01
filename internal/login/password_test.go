package login

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/authelia"
)

func TestSetPasswordChangesOneLoginAndNoOther(t *testing.T) {
	var log []string
	host := newFakeHost(&log)
	path := filepath.Join("/state", authelia.UsersDBFile)
	db := authelia.NewUsers()
	for _, name := range []string{"alice", "bob"} {
		if err := putPassword(db, name, "the old password"); err != nil {
			t.Fatal(err)
		}
	}
	row, _ := db.Get("alice")
	row.Groups = []string{"friends"}
	db.Put(row)
	host.files[path] = db.Render()

	if err := SetPassword(host, "/state", "alice", "the new password"); err != nil {
		t.Fatal(err)
	}
	after, err := authelia.ParseUsers(host.files[path])
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := after.Get("alice")
	if alice.Password == row.Password || len(alice.Groups) != 1 {
		t.Errorf("alice = %+v, want a new digest and the group kept", alice)
	}
	before, _ := db.Get("bob")
	if bob, _ := after.Get("bob"); bob.Password != before.Password {
		t.Error("bob's password changed")
	}

	kept := string(host.files[path])
	if err := SetPassword(host, "/state", "carol", "the new password"); !errors.Is(err, ErrNoRow) {
		t.Errorf("a login nobody has: %v, want ErrNoRow", err)
	}
	if string(host.files[path]) != kept {
		t.Error("a refused change wrote the file")
	}
	if err := SetPassword(host, "/nowhere", "alice", "the new password"); !errors.Is(err, ErrNoRow) {
		t.Errorf("no users file: %v, want ErrNoRow", err)
	}
}
