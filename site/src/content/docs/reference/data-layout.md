---
title: The data layout
description: One filesystem, one path, so every import is a hardlink.
---

Every app mounts the same claim at `/data`:

```
/data/downloads/{tv,movies,tv-4k,movies-4k,music,misc}
/data/media/{tv,movies,tv-4k,movies-4k,music}
```

qBittorrent saves to `downloads/<category>`, and the Arrs' root folders are
`media/<category>`. One filesystem and one path means an import is always a hardlink, never
a copy, and no app needs a remote path mapping.

This is the [TRaSH](https://trash-guides.info/) single-mount layout, with `downloads` in
place of `torrents`. The category names are yours to change, and an existing seedbox's
names, including nested ones like `4K/Movies`, are accepted as they are.
