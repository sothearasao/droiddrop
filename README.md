# DroidDrop

Moves files between your computer and an Android phone, both ways, over USB or Wi-Fi.
For Mac, Windows and Linux. Free and open source.
On a Mac it can take the place of Android File Transfer, which Google no longer offers.

![Dragging a folder from the Mac side to the phone side](docs/media/send.gif)

**[Website](https://sothearasao.github.io/droiddrop/)** · Guides: [Android to Mac](https://sothearasao.github.io/droiddrop/android-to-mac/), [Android to Windows](https://sothearasao.github.io/droiddrop/android-to-windows/) · Download for
**[Mac](https://github.com/sothearasao/droiddrop/releases/latest/download/DroidDrop-mac.zip)** ·
**[Windows](https://github.com/sothearasao/droiddrop/releases/latest/download/DroidDrop-windows-x64.zip)** ·
**[Linux](https://github.com/sothearasao/droiddrop/releases/latest/download/DroidDrop-linux-x64.tar.gz)** ·
**[Android](https://github.com/sothearasao/droiddrop/releases/latest/download/DroidDrop-android.apk)**
(ARM: [Windows](https://github.com/sothearasao/droiddrop/releases/latest/download/DroidDrop-windows-arm64.zip), [Linux](https://github.com/sothearasao/droiddrop/releases/latest/download/DroidDrop-linux-arm64.tar.gz))

- **Side by side:** your computer's folders and your phone's in one window. Drag files across, or
  onto a folder. On a Mac, also from the phone straight to Finder.
- **Carries on:** unplug the phone and plug it back in, or send again later. Files that arrived are skipped.
- **Shows what is going on:** which files are moving, how many at once, how far each one is, and the free space on
  both sides. Over USB the progress is what the phone has really received.
- **Checks:** can compare every file afterwards and send again any that differ.
- **From the phone:** Share in any app, then **Send to computer**.

![Sending photos from the phone to a computer](docs/media/phone.gif)

Both show the real apps with sample files, a simulated USB phone and an Android emulator. They were recorded
with an earlier version, so some details look different now.

| | USB | Wi-Fi |
|---|---|---|
| Android app | not needed | needed |
| Phone setup | turn on USB debugging | install the app and pair once |
| Files go to | `Download/DroidDrop`, or a folder you choose | the same with "All files access", otherwise the app's own folder |

Sending the same thing again skips files that are already there (same size and
date). So if a transfer stops, send again to carry on. If the cable or Wi-Fi drops, it
waits for the phone (five minutes on USB, about one on Wi-Fi) and carries on by itself. A file with the same name
but a different size or date is **replaced**.

A folder you send goes inside the chosen folder. If both have the same name, its contents
go straight in: sending `Trip` to `Pictures/Trip` fills `Pictures/Trip`.

**Verify contents** also compares the SHA-256 checksum of every file, including ones
that were already there, and sends a file again if it differs. This finds corrupt files
whose size and date look right. It is off by default because both sides have to read
every file in full.

**Status: early.** Tested on one real phone (OnePlus, Android 17) from a Mac: USB filled and verified a
47 GB folder, and Wi-Fi sent, verified and fetched files with the phone's screen off. The Mac window has sent
large games to it. Dragging from the phone to the Mac, sending from the phone, and the Windows and Linux
versions have so far been tested only with a stand-in for the phone and on an Android 14 emulator. Not yet tried on real
phones: the hotspot modes, and sharing with an iPhone, including NFC. Reports are welcome.

## Install

**Mac** (macOS 13 or later): unzip `DroidDrop-mac.zip` from the release and move
DroidDrop to Applications. The app is not notarized by Apple, so the first time,
open it, then go to System Settings > Privacy & Security and choose Open Anyway.
USB also needs adb: `brew install android-platform-tools`.

**Windows** (10 or later): unzip `DroidDrop-windows-x64.zip` anywhere and open DroidDrop. The app is not
signed, so Windows may warn you; choose More info, then Run anyway. For USB, click **Set up USB** in the
app, which downloads adb from Google. Some phones also need their maker's USB driver.

**Linux:** unpack `DroidDrop-linux-x64.tar.gz`, run `./install.sh` and open DroidDrop from your
applications. Its window needs Chrome, Chromium, Edge, Brave or Vivaldi. For USB, install adb, for
example `sudo apt install adb`. `./install.sh remove` takes it away again.

**Android** (11 or later): open `DroidDrop-android.apk` on the phone and allow
installing from that source.

To pair over Wi-Fi, turn on receiving in the Android app and tap **Pair a computer**. On
the computer, click **Pair** next to the phone and enter the code. On Windows and Linux you can also type the address yourself.

## Both ways

- **On the phone:** Share in any app and choose **Send to computer**, or pick files in the app's
  **Files** tab. They arrive in `Downloads/DroidDrop`. DroidDrop must be running on the computer. On a Mac
  it stays in the menu bar when you close its window; on Windows and Linux, turn on **Keep receiving when
  this window is closed** in Settings.
- **On the computer:** your computer is on the left and the phone on the right. Select files and click the
  button, or drag them across. They go to the folder that is open on the other side, or into a folder in
  the list if you drop them on it. Double-click opens a file. Works over USB too. On a Mac this is the
  **Files** page, and you can also drag from the phone's side to Finder. On Windows and Linux you can drop
  in files from any other program.
- **The computer's files on the phone:** turn on **Let this phone browse this Mac** (or **computer**). The
  phone then sees Desktop, Documents, Downloads, Music, Pictures and Movies or Videos, and nothing else.

A file on the computer is never replaced; a second one with the same name gets a number.

The window shows why a phone is not connected: receiving is off, the phone paused DroidDrop to
save battery, or it is not on this network.

## Share with an iPhone

The other person installs nothing. On the Android phone, tap **Share** in any app and choose
**Share with iPhone**, or open DroidDrop and tap **Start sharing**. They scan the code with the
iPhone camera, or hold the top of the iPhone against the back of the Android phone if it has
NFC, and type their name. Touching does not work on every phone: on some, such as a OnePlus with
its own Wallet set for payments, the wallet chip answers first. The code always does the same job. After that:

- Tap their name to send. Files appear on their page, to save one by one or as a zip.
- They can send photos and files back. You accept the first time.

Both phones must be on the same Wi-Fi. If not, tap **Use a temporary hotspot**.

This is not AirDrop: the page has to stay open on the iPhone, and files are saved from Safari.
The page is plain HTTP, since browsers accept no certificate for a local address, so on a
shared network others could listen in. The temporary hotspot is encrypted. The link stops
working when you stop sharing, or after 15 minutes with nobody connected.

## Receiving without opening the Android app

Once receiving is on, it stays on in the background and comes back after a restart or an
update. Tap **Allow in background** in the app, or Android may close it. OnePlus, OPPO,
realme, vivo, Xiaomi, Huawei and Honor phones have their own battery saver as well: in
the app's battery settings, choose **Allow background activity** instead of Smart mode. Force stopping the
app turns it off until you open it.

## Speed

USB is usually fastest. On Wi-Fi the network sets the limit, and through a router every
file goes over the air twice. Two ways around that, both without USB debugging:

- **Hotspot:** turn on the phone's hotspot with the 5 GHz band and connect the computer to it.
- **USB tethering:** plug in the cable and turn on USB tethering, on phones whose
  tethering macOS supports.

**Wi-Fi and the cable together:** when you send over Wi-Fi to a paired phone and plug it in with USB debugging on,
DroidDrop notices and uses both. Large files carry on where they are. If you unplug the phone, or Wi-Fi drops,
the other one carries on. This works for sending from the computer, and so far it has been tested only with a stand-in for the phone.

You can switch networks in the middle of a transfer. The computer's internet then uses the phone's
mobile data. Keep the Android app on screen while receiving; phones slow Wi-Fi down
when the screen is off.

## Command line

The app contains a command line tool: `/Applications/DroidDrop.app/Contents/Helpers/droiddrop` on a Mac,
`droiddrop-cli.exe` on Windows and `~/.local/bin/droiddrop` on Linux.

    droiddrop help

    droiddrop devices
    droiddrop send ~/Pictures/Trip
    droiddrop send --verify --dest Pictures ~/Pictures/Trip
    droiddrop ls Pictures
    droiddrop get --to ~/Desktop Pictures/Trip
    droiddrop send --usb SERIAL --streams 6 --dest /sdcard/Movies video.mp4

## How it works

    engine/   Go: finds files, sends them over USB or Wi-Fi; internal/ui is the Windows and Linux window
    mac/      SwiftUI app; runs the engine and shows its progress
    pc/       what goes into the Windows and Linux downloads
    android/  core/ is the receiver, in plain Kotlin; app/ is the screen and service

- **USB:** each stream is a `tar` archive written straight into the phone's own `tar`
  through `adb shell`. Small files are grouped; a file over 32 MB gets its own stream.
  adb takes data faster than the cable carries it, so the phone reports how much its `tar` has read. That is the
  progress you see, and each stream stays at most 32 MB ahead of it.
  Afterwards the sizes on the phone are checked, or the contents with Verify contents.
  On Windows it talks to the adb server directly, since a program's output may be changed there.
- **The Windows and Linux window** is a page in a browser window of its own. The program serves it only on
  127.0.0.1, and only to the window it opened, using a key that works once.
- **Wi-Fi:** TLS 1.3 connections to the app. Small files are sent back to back without
  waiting for replies, and files over 64 MB are split into 16 MB chunks across the
  connections. Data that shrinks is compressed on the way. Every piece has a SHA-256 checksum. See [docs/protocol.md](docs/protocol.md).
- **Wi-Fi and the cable:** adb can connect to a port on the phone, so the cable adds two more connections to the
  same app, with the same check that it is the paired phone. All connections take pieces from one queue, and one that is
  lost gives back what the phone had not confirmed. `--wifi-only` turns this off.

Android does not allow `" * : < > ? \ |` in file names, so these become their wide forms,
such as `？`. Symbolic links are not sent; they are listed as failures.

## Build

    scripts/interop-test.sh        # end-to-end tests; no phone used
    scripts/mac-test.sh            # the Mac app reads progress from several programs at once
    scripts/build-mac.sh 0.12.0     # Go and the Xcode Command Line Tools
    scripts/build-pc.sh            # Windows and Linux; needs only Go
    scripts/build-android.sh       # JDK 17 and the Android SDK
    node scripts/window-test.mjs   # the Windows and Linux window, in a real browser

`build-android.sh` signs with the key named in `~/.droiddrop-signing/keystore.properties`
(`storeFile`, `storePassword`, `keyAlias`). Keep a backup of that folder: Android only
installs an update signed with the same key.

## Support

DroidDrop is free. If it saves you time, you can [support it on Ko-fi](https://ko-fi.com/saosotheara).

## License

[GPL-3.0](LICENSE). You may use, change and share it; if you share a changed version, share its
source under the same license. The Android app uses AndroidX, Kotlin and ZXing (Apache-2.0).

Not affiliated with Google or Apple.
