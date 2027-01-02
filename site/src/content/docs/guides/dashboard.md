---
title: The dashboard
description: The s5n dashboard lists the apps on your box at /, behind the login.
---

The s5n dashboard. Lists the apps on your box, served at `/` behind the login. It only
shows status when an app is down.

Apps are grouped by what they do, with the version the chart deploys for each one. Select
an app to open it. An app whose route is turned off isn't listed. An app that stops
answering is marked with the time it stopped. If box has an open notice, a banner shows it
above the apps.

Settings has the following:

- layout, grouping, theme and appearance, remembered on this device
- a button back to the box's theme when another one is chosen
- the s5n release your box runs
- the name you are signed in as
- sign out

The dashboard is on by default. `box configure` doesn't ask about it. An existing box gets
it on its next `box update`, with no change to your values file.

## Turning it off

To turn it off, set the following in your values file (`~/.config/s5n/values.yaml`) and
run `box apply`:

```yaml
dashboard:
  enabled: false
```

This removes the page and its read-only API. Your apps and their data are left alone. To
turn it back on, remove the key or set `enabled: true`, then run `box apply`.

If you install the chart with Helm, set the same key in the values file you pass to `helm`
and upgrade the release.
