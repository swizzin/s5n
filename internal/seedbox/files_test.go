package seedbox

import "testing"

func TestDefaultFiles(t *testing.T) {
	for _, tc := range []struct {
		name, home, values string
	}{
		{"with a home", "/home/alice", "/home/alice/.config/box/values.yaml"},
		{"without one", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", tc.home)
			want := Files{Grant: "/etc/s5n/seedboxes/root.yaml", Values: tc.values}
			if got := DefaultFiles(); got != want {
				t.Errorf("DefaultFiles() = %+v, want %+v", got, want)
			}
		})
	}
}
