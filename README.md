# ALG USB Builder

Makes a bootable Arch Linux USB stick on **Linux** and **Windows**. It builds the ISO when you make the stick,
from that day's Arch Linux packages, in the flavour you choose.

1. **Choose what to put on the stick**
   - **Build Arch Linux now**, in one of these flavours:

     | Flavour | What you get | ISO |
     |---|---|---|
     | Arch Linux | the standard ISO: a text console with `archinstall` | ~1.3 GB |
     | KDE Plasma | live Plasma desktop | ~2.1 GB |
     | GNOME | live GNOME desktop | ~1.9 GB |
     | Xfce | live Xfce desktop | ~1.7 GB |
     | Cinnamon | live Cinnamon desktop | ~1.9 GB |
     | MATE | live MATE desktop | ~2.0 GB |
     | LXQt | live LXQt desktop | ~1.8 GB |

     Every flavour starts from archiso's own `releng` profile, the one the official ISO is built from. The desktop
     flavours add the desktop, Firefox, GParted and NetworkManager, log in automatically as the live user `arch`
     (no password, sudo allowed) and have an **Install Arch Linux** icon that runs `archinstall` in a terminal.
     Options: the NVIDIA driver (`nvidia-open`) and any extra packages from the Arch repos.

     **ALG edition** (KDE Plasma, GNOME and Xfce): tick *Arch Linux GUI (ALG) edition* to build the
     [Arch Linux GUI](https://github.com/arch-linux-gui) version of that desktop instead. It adds ALG's package
     repositories (`arch-linux-gui.github.io`) next to Arch's and installs ALG's Calamares installer, themes, settings
     and apps (Welcome app, App Store, Firefox settings and so on), and the ISO's **Install Arch Linux (ALG)** icon
     starts Calamares instead of `archinstall`. The packages come from ALG's repos, built by that project, not from
     Arch. Packages that ALG has dropped are left out with a note in the log; if its installer packages disappear the
     build stops. From the command line: `alg-usb-builder --build plasma --alg`.

     Building takes 10–30 minutes and needs Arch Linux to run in. The app uses one of these:

     | Where it builds | On | Notes |
     |---|---|---|
     | This Arch Linux system | Arch | runs `mkarchiso` as root (password prompt); installs archiso if needed, which runs `pacman -Syu` |
     | Docker or Podman | any Linux, Windows (Docker Desktop) | a fresh `archlinux` container each time; packages are cached in a Docker volume |
     | Arch Linux on WSL | Windows | `wsl --install archlinux` once; the app updates it before building |

     It needs about 15 GB free where it builds. Finished ISOs stay in the app's cache, so the same flavour can be
     written again without rebuilding (*Use the one built …*).
   - **Download the official ISO**: the latest monthly release from the Arch mirror, checked against its SHA-256.
   - **Use an ISO file** you already have.

   Files are kept in `~/.cache/alg-usb-builder` (Linux) or `%LOCALAPPDATA%\alg-usb-builder` (Windows).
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

## Building from the command line

```sh
alg-usb-builder --build plasma [--engine native|docker|podman|wsl] [--nvidia] [--extra "htop git"]
```

The *Test ISO builds* workflow uses this to build every flavour and boot it in QEMU (on demand, and monthly the day
after Arch's ISO release, which catches renamed packages early). The build itself is `build/build.sh`, which can
also be run by hand as root on Arch: `build.sh --flavour gnome --out ~/isos`.

## Releasing

Actions → *Build and release* → *Run workflow*, and enter a version (for example `1.0.1`). It builds both apps,
smoke-tests the Linux one and publishes a `v1.0.1` release. Every push to `main` also builds both apps; they're
attached to the workflow run.
