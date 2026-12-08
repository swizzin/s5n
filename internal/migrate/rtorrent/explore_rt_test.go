package rtorrent

import (
	"context"
	"fmt"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func TestExploreGaps(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, `# swizzin-ish
directory.default.set = /home/u/torrents/rtorrent
session.path.set = /home/u/.sessions/
network.scgi.open_local = /home/u/.rtorrent.socket
execute.nothrow = chmod,777,/home/u/.rtorrent.socket
execute = {sh,-c,/usr/bin/php /srv/rutorrent/php/initplugins.php u &}
execute.nothrow = mkdir,-p,/home/u/watch
schedule = watch_directory,5,5,load.start=/home/u/watch/*.torrent
schedule = untied_directory,5,5,stop_untied=
execute2 = chmod,"g+w,o=",/home/u/.rtorrent.socket
method.insert = d.complete_custom,simple|private,false,false,""
`)
	in := rewrite.Input{App: "rtorrent", Dir: dir, Plan: testPlan()}
	rep, err := (rewriter{}).Check(context.Background(), in)
	fmt.Printf("err=%v\nuncovered=%v\nchanges=%v\n", err, rep.Uncovered, rep.Changes)
	if _, err := (rewriter{}).Write(context.Background(), in); err != nil {
		fmt.Printf("write err=%v\n", err)
	}
	fmt.Printf("rc now:\n%s\n", read(t, dir, rcRel))
}
