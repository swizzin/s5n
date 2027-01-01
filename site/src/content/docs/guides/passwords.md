---
title: Passwords
description: The two passwords of a seedbox, and how to change them.
---

A seedbox has two passwords:

- **The login** is for the login page. box keeps only its hash.
- **The app password** is for TVs, phones, e-readers and desktop clients. Jellyfin, Emby,
  Calibre-Web, Navidrome and Deluge's desktop client share it. box prints it once.

Both use your login's name.

## Change the login

```sh
sudo box chpasswd
```

Use at least 12 characters, or leave it empty and box will make one. Add `--sign-out` to sign out
all browsers.

## Change the app password

```sh
sudo box chpasswd --apps
```

This is also the fix for a lost app password. It replaces any password you set in an app yourself.

- Your devices will need the new password. Emby keeps signed-in devices until you remove them.
- Calibre-Web and Deluge will restart.
- If you changed the password in Emby or Navidrome, you have to change it there again.

It can't contain spaces, accented letters, `"`, `\` or `:`.

Boxes with one password per app keep them until you run this.

## In a script

```sh
sudo box chpasswd --yes --password-file ./password
```

Without `--password-file`, box makes the password and prints it.
