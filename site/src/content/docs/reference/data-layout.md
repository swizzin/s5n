---
title: The data layout
description: One filesystem, one path, so every import is a hardlink.
---

Every app mounts the same claim at `/data`:

```
/data/downloads/<category>     qBittorrent save paths
/data/media/<category>         Arr root folders
/data/media/books              Calibre-Web's library
/data/sync                     Syncthing's default folder
```

Each enabled Arr instance has one category: one directory under `/data/downloads` and one
under `/data/media` (`tv` and `movies`, `tv-4k` and `movies-4k` for the 4K instances, and
`music` for Lidarr). Prowlarr's own grabs save under `/data/downloads/prowlarr`,
except with Deluge, which saves them in `/data/downloads`.

qBittorrent saves to `downloads/<category>`, and the Arrs' root folders are
`media/<category>`. One filesystem and one path means an import is always a hardlink, never
a copy, and no app needs a remote path mapping.

This is the [TRaSH](https://trash-guides.info/) single-mount layout, with `downloads` in
place of `torrents`. The category names are yours to change, and an existing seedbox's
names, including nested ones like `4K/Movies`, are accepted as they are.
