#!/usr/bin/env bash
# Builds an Arch Linux ISO of the chosen flavour from the current Arch repos.
# Runs as root inside Arch Linux: the user's own Arch system, an archlinux container
# (Docker/Podman) or Arch on WSL. Started by ALG USB Builder; can also be run by hand:
#
#   build.sh --flavour plasma --out /path/to/dir [--alg] [--nvidia] [--extra "pkg1 pkg2"]
#            [--work /var/tmp/dir] [--update-system] [--owner UID:GID]
#
# --alg (plasma, gnome and xfce only) builds the Arch Linux GUI edition: ALG's package repos,
# its Calamares installer, themes, settings and apps, instead of archinstall.
#
# The base is archiso's own "releng" profile (the one the official ISO is built from),
# taken from the installed archiso package, so it always matches the current Arch release.
# Desktop flavours add a desktop, a live user "arch" that logs in automatically,
# NetworkManager, and an "Install Arch Linux" shortcut that starts archinstall.
#
# Progress lines for the app start with "@@ ".
set -euo pipefail

flavour=official out="" alg=0 nvidia=0 extra="" work=/var/tmp/arch-usb-build update_system=0 owner=""
while (( $# )); do
    case $1 in
        --flavour) flavour=$2; shift ;;
        --out) out=$2; shift ;;
        --alg) alg=1 ;;
        --nvidia) nvidia=1 ;;
        --extra) extra=$2; shift ;;
        --work) work=$2; shift ;;
        --update-system) update_system=1 ;;
        --owner) owner=$2; shift ;;
        *) echo "unknown option: $1" >&2; exit 2 ;;
    esac
    shift
done
[[ -n $out ]] || { echo "--out is required" >&2; exit 2; }
[[ $(id -u) == 0 ]] || { echo "build.sh must run as root" >&2; exit 2; }
command -v pacman >/dev/null || { echo "this must run in Arch Linux (pacman not found)" >&2; exit 2; }

stage() { printf '@@ STAGE %s\n' "$*"; }
note()  { printf '@@ NOTE %s\n' "$*"; }
fail()  { printf '@@ ERROR %s\n' "$*"; exit 1; }

MIN_ARCHISO=92

# ---------------------------------------------------------------- flavours
# term: the terminal the "Install Arch Linux" shortcut opens
# dm: display manager unit; session: the session started by autologin
case $flavour in
    official)
        title="Arch Linux" pkgs=() dm="" ;;
    plasma)
        title="Arch Linux (KDE Plasma)" dm=sddm session=plasma term="konsole -e"
        pkgs=(plasma-desktop plasma-nm plasma-pa powerdevil kscreen bluedevil breeze-gtk kde-gtk-config
              sddm sddm-kcm konsole dolphin kate ark spectacle partitionmanager plasma-systemmonitor
              xdg-desktop-portal-kde) ;;
    gnome)
        title="Arch Linux (GNOME)" dm=gdm session=gnome term="kgx -e"
        pkgs=(gnome-shell gdm gnome-control-center gnome-console nautilus gnome-text-editor gnome-disk-utility
              gnome-system-monitor gnome-keyring gnome-backgrounds gnome-tweaks xdg-desktop-portal-gnome
              gnome-bluetooth-3.0 gvfs) ;;
    xfce)
        title="Arch Linux (Xfce)" dm=lightdm session=xfce term="xfce4-terminal -x"
        pkgs=(xfce4 xfce4-goodies lightdm lightdm-gtk-greeter xorg-server network-manager-applet pavucontrol
              blueman gvfs) ;;
    cinnamon)
        title="Arch Linux (Cinnamon)" dm=lightdm session=cinnamon term="gnome-terminal --"
        pkgs=(cinnamon lightdm lightdm-gtk-greeter xorg-server gnome-terminal network-manager-applet blueman
              xed gvfs) ;;
    mate)
        title="Arch Linux (MATE)" dm=lightdm session=mate term="mate-terminal -x"
        pkgs=(mate mate-extra lightdm lightdm-gtk-greeter xorg-server network-manager-applet blueman gvfs) ;;
    lxqt)
        title="Arch Linux (LXQt)" dm=sddm session=lxqt term="qterminal -e"
        pkgs=(lxqt openbox breeze-icons sddm xorg-server network-manager-applet pavucontrol-qt gvfs) ;;
    *) fail "unknown flavour '$flavour' (official, plasma, gnome, xfce, cinnamon, mate, lxqt)" ;;
esac
desktop=0; [[ -n $dm ]] && desktop=1
assets=$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/alg
optional=()   # packages that are left out, with a note, if they have gone from the repos
if (( alg )); then
    case $flavour in plasma|gnome|xfce) ;; *) fail "the ALG edition exists for plasma, gnome and xfce only" ;; esac
    [[ -d $assets ]] || fail "the ALG files are missing ($assets)"
    title="Arch Linux GUI (${title#Arch Linux (}"
    # Package lists follow ALG's own editions. calamares and the alg-* packages come from ALG's
    # repos (arch-linux-gui.github.io); everything outside "required" is dropped if it has vanished.
    common=(xorg bash-completion networkmanager base-devel pacman-contrib xf86-input-libinput
            bluez-utils sudo mesa xdg-utils xdg-user-dirs grub os-prober
            alg-welcome alg-app-store alg-fastfetch-config alg-hooks alg-firefox-settings alg-set-once alg-logo
            firefox fastfetch vlc cups yay tela-circle-icon ttf-ms-fonts noto-fonts noto-fonts-cjk)
    required=(calamares alg-theme-cala-config)
    case $flavour in
        plasma)
            required+=(plasma-meta sddm alg-plasma-settings)
            pkgs=(plasma-meta sddm alg-plasma-settings pipewire-pulse linux-headers konsole kate dolphin dolphin-plugins
                  ark spectacle gwenview filelight kcalc okular mcmojave-cursors) ;;
        gnome)
            required+=(gnome gdm alg-gnome-settings)
            pkgs=(gnome gdm gnome-tweaks alg-gnome-settings gnome-browser-connector gnome-shell-extensions pipewire-pulse
                  vimix-cursors orchis-theme-git archlinux-wallpaper bluez gnome-bluetooth-3.0 qt6-wayland) ;;
        xfce)
            required+=(xfce4 lightdm alg-xfce-settings)
            pkgs=(xfce4 xfce4-goodies lightdm lightdm-gtk-greeter network-manager-applet xf86-video-intel mugshot
                  thunar-archive-plugin file-roller alg-xfce-settings pulseaudio pulseaudio-alsa pulseaudio-bluetooth
                  pavucontrol gvfs galculator xdotool system-config-printer bluez blueman alg-qogir-theme) ;;
    esac
    pkgs+=("${common[@]}" calamares alg-theme-cala-config)
    for p in "${pkgs[@]}"; do [[ " ${required[*]} " == *" $p "* ]] || optional+=("$p"); done
    (( nvidia )) && pkgs+=(nvidia-settings)
elif (( desktop )); then
    pkgs+=(networkmanager pipewire pipewire-pulse pipewire-alsa wireplumber bluez bluez-utils
           firefox gparted mesa vulkan-radeon vulkan-intel noto-fonts noto-fonts-emoji
           xdg-user-dirs xdg-utils archinstall sudo)
fi
(( nvidia )) && pkgs+=(nvidia-open nvidia-utils)
optional+=($extra)
for p in $extra; do pkgs+=("$p"); done

# ---------------------------------------------------------------- tools
stage "Preparing the build tools"
if [[ ! -s /etc/pacman.d/gnupg/pubring.gpg && ! -s /etc/pacman.d/gnupg/pubring.kbx ]]; then
    pacman-key --init >/dev/null
    pacman-key --populate archlinux >/dev/null
fi
archiso_ver() { pacman -Q archiso 2>/dev/null | awk '{split($2, v, "-"); print v[1]}'; }
if (( update_system )); then
    note "Updating Arch and installing archiso (pacman -Syu)"
    pacman -Syu --needed --noconfirm archiso
elif [[ -z $(archiso_ver) ]] || (( $(archiso_ver) < MIN_ARCHISO )); then
    fail "archiso ${MIN_ARCHISO} or newer is needed (found: $(archiso_ver || true)). Allow the app to update your system, or run: sudo pacman -Syu archiso"
fi
note "archiso $(archiso_ver), $(pacman -Q linux 2>/dev/null || echo 'kernel from the repos')"
releng=/usr/share/archiso/configs/releng
[[ -d $releng ]] || fail "archiso's releng profile is missing ($releng)"

# ---------------------------------------------------------------- profile
stage "Preparing the ${title} profile"
rm -rf "$work"
mkdir -p "$work"
prof=$work/profile
cp -a "$releng" "$prof"
root=$prof/airootfs

pm=(pacman)
if (( alg )); then
    # ALG's own package repos, next to Arch's, for the build and for the installed system
    cat >> "$prof/pacman.conf" <<'ALGREPOS'

[alg-repo]
SigLevel = Optional TrustedOnly
Server = https://arch-linux-gui.github.io/$repo/$arch

[alg-settings]
SigLevel = Optional TrustedOnly
Server = https://arch-linux-gui.github.io/$repo/$arch
ALGREPOS
    mkdir -p "$root/etc"
    cp "$prof/pacman.conf" "$root/etc/pacman.conf"
    dbtmp=$work/db
    mkdir -p "$dbtmp"
    pm=(pacman --config "$prof/pacman.conf" --dbpath "$dbtmp")
fi

# Check every added package exists before the long build: optional extras that are gone are
# dropped with a note, but a missing desktop package stops the build.
if (( ${#pkgs[@]} )); then
    if (( alg )); then stage "Checking ${#pkgs[@]} packages against the Arch and ALG repos"
    else stage "Checking ${#pkgs[@]} packages against the Arch repos"; fi
    "${pm[@]}" -Sy >/dev/null || fail "could not sync the package databases (is arch-linux-gui.github.io reachable?)"
    mapfile -t missing < <("${pm[@]}" -Sp --print-format '%n' "${pkgs[@]}" 2>&1 >/dev/null | sed -n 's/^error: target not found: //p')
    if (( ${#missing[@]} )); then
        bad_extra=() bad_core=()
        for m in "${missing[@]}"; do
            if [[ " ${optional[*]} " == *" $m "* ]]; then bad_extra+=("$m"); else bad_core+=("$m"); fi
        done
        (( ${#bad_core[@]} )) && fail "these ${flavour} packages are no longer in the package repos: ${bad_core[*]} (the app needs an update)"
        note "Not in the repos any more, left out: ${bad_extra[*]}"
        keep=()
        for p in "${pkgs[@]}"; do [[ " ${bad_extra[*]} " == *" $p "* ]] || keep+=("$p"); done
        pkgs=("${keep[@]}")
    fi
    printf '%s\n' "${pkgs[@]}" >> "$prof/packages.x86_64"
fi

slug=${flavour}; [[ $flavour == official ]] && slug=""
iso_name="archlinux${slug:+-$slug}"
label_tag=$(echo "${slug:0:6}" | tr a-z A-Z)
if (( alg )); then iso_name="alg-${flavour}"; label_tag="ALG$(echo "${flavour:0:3}" | tr a-z A-Z)"; fi
sed -i \
    -e "s/^iso_name=.*/iso_name=\"${iso_name}\"/" \
    -e "s/^iso_label=\"ARCH_/iso_label=\"ARCH${label_tag:+_$label_tag}_/" \
    -e "s/^iso_application=.*/iso_application=\"${title} Live\"/" \
    "$prof/profiledef.sh"

if (( desktop )); then
    sysd=$root/etc/systemd/system
    # NetworkManager replaces releng's systemd-networkd + iwd (they would fight over the interfaces)
    rm -f "$sysd/multi-user.target.wants/systemd-networkd.service" "$sysd/multi-user.target.wants/iwd.service" \
          "$sysd/sockets.target.wants/systemd-networkd.socket" "$sysd/dbus-org.freedesktop.network1.service" \
          "$sysd/network-online.target.wants/systemd-networkd-wait-online.service"
    rm -rf "$sysd/systemd-networkd-wait-online.service.d"
    mkdir -p "$sysd/multi-user.target.wants" "$sysd/network-online.target.wants" "$sysd/bluetooth.target.wants"
    ln -sf /usr/lib/systemd/system/NetworkManager.service "$sysd/multi-user.target.wants/NetworkManager.service"
    ln -sf /usr/lib/systemd/system/NetworkManager-wait-online.service "$sysd/network-online.target.wants/NetworkManager-wait-online.service"
    ln -sf /usr/lib/systemd/system/NetworkManager-dispatcher.service "$sysd/dbus-org.freedesktop.nm-dispatcher.service"
    ln -sf /usr/lib/systemd/system/bluetooth.service "$sysd/bluetooth.target.wants/bluetooth.service"
    ln -sf /usr/lib/systemd/system/bluetooth.service "$sysd/dbus-org.bluez.service"
    ln -sf "/usr/lib/systemd/system/${dm}.service" "$sysd/display-manager.service"
    ln -sf /usr/lib/systemd/system/graphical.target "$sysd/default.target"

    # Live user "arch": no password, sudo without one, logs in automatically.
    echo 'arch:x:1000:1000:Live user:/home/arch:/bin/bash' >> "$root/etc/passwd"
    echo 'arch::14871::::::' >> "$root/etc/shadow"
    cat > "$root/etc/group" <<'EOF'
root:x:0:root
wheel:x:998:arch
autologin:x:1001:arch
arch:x:1000:
EOF
    cat > "$root/etc/gshadow" <<'EOF'
root:!*::root
wheel:!*::arch
autologin:!*::arch
arch:!*::
EOF
    mkdir -p "$root/etc/sudoers.d"
    echo 'arch ALL=(ALL:ALL) NOPASSWD: ALL' > "$root/etc/sudoers.d/10-live-user"
    case $dm in
        sddm)
            mkdir -p "$root/etc/sddm.conf.d"
            printf '[Autologin]\nUser=arch\nSession=%s\nRelogin=false\n' "$session" > "$root/etc/sddm.conf.d/10-live.conf" ;;
        gdm)
            mkdir -p "$root/etc/gdm"
            printf '[daemon]\nAutomaticLoginEnable=True\nAutomaticLogin=arch\n' > "$root/etc/gdm/custom.conf" ;;
        lightdm)
            mkdir -p "$root/etc/lightdm/lightdm.conf.d"
            printf '[Seat:*]\nautologin-user=arch\nautologin-session=%s\nuser-session=%s\n' "$session" "$session" \
                > "$root/etc/lightdm/lightdm.conf.d/10-live.conf" ;;
    esac

    mkdir -p "$root/usr/share/applications" "$root/usr/local/bin" "$root/home/arch/Desktop"
    if (( alg )); then
        # ALG's Calamares installer. alg-theme-cala-config brings its settings; these are the
        # helper scripts those settings run, adapted to the live user "arch".
        inst=install-alg.desktop
        cat > "$root/usr/share/applications/$inst" <<'DESKTOP'
[Desktop Entry]
Type=Application
Name=Install Arch Linux (ALG)
Comment=Install Arch Linux GUI to this computer
Icon=calamares
Exec=/etc/calamares/launch.sh
Terminal=false
Categories=System;
DESKTOP
        install -m 755 "$assets"/bin/alg-preset "$assets"/bin/alg-finalisation "$assets"/bin/alg-remove-nvidia \
                       "$assets"/bin/alg-live-home "$root/usr/local/bin/"
        mkdir -p "$root/etc/mkinitcpio.d"
        install -m 644 "$assets/mkinitcpio.d/alg" "$root/etc/mkinitcpio.d/alg"
        # Files that ALG's packages may own as well are staged here and put in place after the
        # packages are installed (archiso copies the overlay first, and pacman would refuse to
        # overwrite them), by customize_airootfs.sh below. Existing files are never replaced.
        stage_dir=$root/usr/share/alg-usb-builder/files
        mkdir -p "$stage_dir/etc/skel/.config/autostart"
        install -m 644 "$assets/skel-autostart/welcome.desktop" "$stage_dir/etc/skel/.config/autostart/welcome.desktop"
        cp -a "$assets/wallpapers/$flavour/." "$stage_dir/"
        if [[ $flavour == xfce ]]; then
            mkdir -p "$stage_dir/etc/lightdm"
            install -m 644 "$assets/xfce/lightdm-gtk-greeter.conf" "$stage_dir/etc/lightdm/lightdm-gtk-greeter.conf"
        fi
        mkdir -p "$root/root"
        cat > "$root/root/customize_airootfs.sh" <<'CUSTOM'
#!/bin/bash
cp -an /usr/share/alg-usb-builder/files/. /
rm -rf /usr/share/alg-usb-builder
# ALG's installer removes the live user at the end; here that user is "arch"
if [ -f /etc/calamares/modules/removeuser.conf ]; then
    sed -i 's/^username:.*/username: arch/' /etc/calamares/modules/removeuser.conf
fi
CUSTOM
        chmod 755 "$root/root/customize_airootfs.sh"
        # the live user's home is filled from /etc/skel at boot, when the ALG packages' files are there
        cat > "$sysd/live-home.service" <<'UNIT'
[Unit]
Description=Set up the live user's home
Before=display-manager.service
[Service]
Type=oneshot
ExecStart=/usr/local/bin/alg-live-home
[Install]
WantedBy=multi-user.target
UNIT
        ln -sf ../live-home.service "$sysd/multi-user.target.wants/live-home.service"
    else
        # "Install Arch Linux": desktop icon and menu entry that start archinstall in a terminal.
        inst=install-arch.desktop
        cat > "$root/usr/local/bin/install-arch" <<'EOF'
#!/bin/bash
echo "Arch Linux installer (archinstall)"
echo "It will ask about disks, desktop, users and so on, then install. Ctrl+C quits."
echo
sudo archinstall
echo
read -rp "archinstall has finished. Press Enter to close this window. "
EOF
        cat > "$root/usr/share/applications/$inst" <<EOF
[Desktop Entry]
Type=Application
Name=Install Arch Linux
Comment=Install Arch Linux to this computer with archinstall
Icon=system-software-install
Exec=${term} /usr/local/bin/install-arch
Terminal=false
Categories=System;
EOF
        cp "$root/usr/share/applications/$inst" "$root/home/arch/Desktop/"
        chmod +x "$root/home/arch/Desktop/$inst"
    fi
    # GNOME has no desktop icons: put the installer in the dash instead.
    if [[ $flavour == gnome ]]; then
        mkdir -p "$root/etc/dconf/db/local.d" "$root/etc/dconf/profile"
        printf 'user-db:user\nsystem-db:local\n' > "$root/etc/dconf/profile/user"
        printf "[org/gnome/shell]\nfavorite-apps=['"$inst"', 'firefox.desktop', 'org.gnome.Nautilus.desktop', 'org.gnome.Console.desktop']\n" \
            > "$root/etc/dconf/db/local.d/99-live"
        # compiled at boot (dconf update needs the dconf binary from the image)
        mkdir -p "$sysd/multi-user.target.wants"
        cat > "$sysd/live-dconf-update.service" <<'EOF'
[Unit]
Description=Compile dconf defaults for the live session
Before=display-manager.service
[Service]
Type=oneshot
ExecStart=/usr/bin/dconf update
[Install]
WantedBy=multi-user.target
EOF
        ln -sf ../live-dconf-update.service "$sysd/multi-user.target.wants/live-dconf-update.service"
    fi
    cat >> "$prof/profiledef.sh" <<'EOF'
file_permissions+=(
  ["/etc/gshadow"]="0:0:400"
  ["/etc/sudoers.d"]="0:0:750"
  ["/etc/sudoers.d/10-live-user"]="0:0:440"
  ["/home/arch"]="1000:1000:750"
  ["/home/arch/Desktop"]="1000:1000:755"
)
EOF
    if (( alg )); then
        cat >> "$prof/profiledef.sh" <<'EOF'
file_permissions+=(
  ["/usr/local/bin/alg-preset"]="0:0:755"
  ["/usr/local/bin/alg-finalisation"]="0:0:755"
  ["/usr/local/bin/alg-remove-nvidia"]="0:0:755"
  ["/usr/local/bin/alg-live-home"]="0:0:755"
)
EOF
    else
        printf 'file_permissions+=(\n  ["/home/arch/Desktop/install-arch.desktop"]="1000:1000:755"\n  ["/usr/local/bin/install-arch"]="0:0:755"\n)\n' >> "$prof/profiledef.sh"
    fi
fi
if (( nvidia )); then
    # nvidia-open needs kernel modesetting; keep nouveau out of the way.
    mkdir -p "$root/etc/modprobe.d"
    printf 'blacklist nouveau\noptions nvidia_drm modeset=1 fbdev=1\n' > "$root/etc/modprobe.d/nvidia-live.conf"
fi

# ---------------------------------------------------------------- build
stage "Building ${title} (downloading packages, then compressing; this takes a while)"
mkdir -p "$out"
before=$(date +%s)
mkarchiso -v -w "$work/w" -o "$work/out" "$prof" 2>&1 | while IFS= read -r line; do
    printf '%s\n' "$line"
    case $line in
        *"Installing packages to"*) printf '@@ STAGE Downloading and installing packages\n' ;;
        *"Creating SquashFS image"*|*"Creating a squashfs image"*) printf '@@ STAGE Compressing the system image\n' ;;
        *"Creating ISO image"*|*"Creating an ISO9660 image"*) printf '@@ STAGE Writing the ISO file\n' ;;
    esac
done
iso=$(ls -t "$work/out/${iso_name}"-*.iso 2>/dev/null | head -1)
[[ -n $iso ]] || fail "mkarchiso didn't produce an ISO"
name=$(basename "$iso")
stage "Saving ${name}"
rm -f "$out/${iso_name}"-*.iso "$out/${iso_name}"-*.iso.sha256
cp "$iso" "$out/$name.partial"
mv "$out/$name.partial" "$out/$name"
(cd "$out" && sha256sum "$name" > "$name.sha256")
[[ -n $owner ]] && chown "$owner" "$out/$name" "$out/$name.sha256"
rm -rf "$work"
printf '@@ DONE %s %s %ds\n' "$out/$name" "$(stat -c %s "$out/$name")" $(( $(date +%s) - before ))
