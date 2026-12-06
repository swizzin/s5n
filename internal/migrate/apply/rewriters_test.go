package apply

// rewriters_test.go links every rewriter into the test binary.
//
// A rewriter files itself under its catalog app from its own init()
// (internal/migrate/rewrite, Register), so a package that is not linked has no
// rewriter at all and every plan naming its app is refused. That is the same

import (
	_ "github.com/swizzin/s5n/internal/migrate/arr"
	_ "github.com/swizzin/s5n/internal/migrate/autobrr"
	_ "github.com/swizzin/s5n/internal/migrate/bazarr"
	_ "github.com/swizzin/s5n/internal/migrate/calibreweb"
	_ "github.com/swizzin/s5n/internal/migrate/emby"
	_ "github.com/swizzin/s5n/internal/migrate/filebrowser"
	_ "github.com/swizzin/s5n/internal/migrate/jackett"
	_ "github.com/swizzin/s5n/internal/migrate/jellyfin"
	_ "github.com/swizzin/s5n/internal/migrate/jfago"
	_ "github.com/swizzin/s5n/internal/migrate/maintainerr"
	_ "github.com/swizzin/s5n/internal/migrate/nzbhydra2"
	_ "github.com/swizzin/s5n/internal/migrate/peerbanhelper"
	_ "github.com/swizzin/s5n/internal/migrate/plex"
	_ "github.com/swizzin/s5n/internal/migrate/qbit"
	_ "github.com/swizzin/s5n/internal/migrate/qui"
	_ "github.com/swizzin/s5n/internal/migrate/sabnzbd"
	_ "github.com/swizzin/s5n/internal/migrate/seerr"
	_ "github.com/swizzin/s5n/internal/migrate/syncthing"
	_ "github.com/swizzin/s5n/internal/migrate/tautulli"
)
