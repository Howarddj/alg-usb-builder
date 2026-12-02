# ALG USB Builder

Makes a bootable USB stick for **Arch Linux** or an **Arch Linux GUI (ALG)** edition, on **Linux** and **Windows**.

1. **Choose what to put on the stick**
   - *Arch Linux (official installer)*: the latest monthly ISO from the official mirror.
   - *ALG Plasma / GNOME / Xfce*: the latest ISO published by the *Build ISO* workflow in
     [Howarddj/alg-plasma](https://github.com/Howarddj/alg-plasma), [alg-gnome](https://github.com/Howarddj/alg-gnome)
     and [alg-xfce](https://github.com/Howarddj/alg-xfce). Releases over 2 GiB come in parts; the app joins them.
   - *Build ALG … on this computer* (Arch Linux only): clones the edition and runs its `buildiso` with today's packages.
   - *An ISO file on this computer*.

   Downloads resume if the connection drops and are checked against the published SHA-256 before use.
   They're kept in `~/.cache/alg-usb-builder` (Linux) or `%LOCALAPPDATA%\alg-usb-builder` (Windows).
2. **Choose the USB stick.** Only USB and removable disks are offered, and never the disk your system runs from.
3. **Write.** Type `ERASE` to confirm. The stick is unmounted, written, then read back and compared with the image.

## Updates

The app checks this repository's latest release when it starts, and *Check for updates* in the header checks on
demand. When there's a newer version, *Update and restart* downloads the zip for your system, checks it against the
release's `SHA256SUMS`, replaces the app's own executable and reopens the window in the new version. *Skip this
version* hides that release's banner; the start-up check can be turned off in the same panel. Settings are kept in
`~/.config/alg-usb-builder/settings.json` (Windows: `%APPDATA%\alg-usb-builder\settings.json`).

If the app sits in a folder you can't write to (for example `/usr/bin`), it tells you about the new version and links
to the release instead. The update check needs this repository to be public: GitHub hides private releases from apps.

## Download

Get the latest from [Releases](https://github.com/Howarddj/alg-usb-builder/releases/latest):
`alg-usb-builder-…-windows-x64.zip` or `alg-usb-builder-…-linux-x86_64.zip`.

## Install

- **Linux:** unzip, then `./install.sh` (adds it to your app menu), or just run `./alg-usb-builder`.
  Writing asks for your password through polkit (`pkexec`).
- **Windows 10/11:** unzip and run `alg-usb-builder.exe`. Writing shows the usual administrator (UAC) prompt.
  The program isn't code-signed, so SmartScreen may warn the first time: *More info → Run anyway*.

The window is Edge or Chromium/Chrome in app mode (or your default browser). The app serves it on `127.0.0.1` only,
behind a secret key that changes every launch, and quits a couple of minutes after the window is closed.
Only the small writer step runs with administrator rights. Log: `alg-usb-builder.log` in the cache folder.

## Build from source

Go 1.22 or newer, standard library only:

```sh
go build -trimpath -ldflags "-s -w" -o alg-usb-builder .
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o alg-usb-builder.exe .
```

## Releasing

Actions → *Build and release* → *Run workflow*, and enter a version (for example `1.0.1`). It builds both apps,
smoke-tests the Linux one and publishes a `v1.0.1` release. Every push to `main` also builds both apps; they're
attached to the workflow run.
