# Images

## What an image contains

An image has only what most builds need:

- the operating system and its updates;
- Git and a C and C++ compiler: build-essential on Ubuntu, Xcode on macOS,
  the Visual Studio Build Tools on Windows;
- the package manager: apt on Ubuntu, Homebrew on macOS, winget on Windows;
- [mise](https://mise.jdx.dev);
- the tools and packages that its jobs used (Baked tools and packages);
- the `setup` scripts of the host's settings ([Hosts](hosts.md#settings)).

GitHub's images have much more. A job that works on GitHub can find a
program missing here. Install it in the job, or add it to the repository's
mise config.

- **Ubuntu** is the oldest Ubuntu LTS with standard support. A program
  built on an old C library (glibc) runs on more Linux systems. home-ci moves
  to the next LTS when support ends: for 22.04, in April 2027. Jobs run as
  `runner`, with `sudo`.
- **Windows** has Developer Mode and long paths. Jobs run as an
  administrator. Windows Update is off in job VMs.
- **macOS** is Cirrus Labs' image with the newest Xcode, and the iOS,
  watchOS and tvOS platforms. Jobs run as `admin`, with `sudo`. visionOS is
  not in the image. To add it, use a `setup` script that runs
  `sudo -u "$HOMECI_JOB_USER" -H xcodebuild -downloadPlatform visionOS`.

## Faster jobs with mise

This is optional. Without mise, a job installs its tools in each new VM.
With mise, home-ci adds the tools to the image, so later jobs start with
them.

```yaml
jobs:
  build:
    runs-on: home-ci-ubuntu-x64
    steps:
      - uses: actions/checkout@v4
      - uses: cjbarth/home-ci/setup@main
      - run: cargo test
```

The repository's `mise.toml` names the tools in `[tools]` and the system
packages in `[bootstrap.packages]`. [`examples/mise.toml`](../examples/mise.toml)
is an example.

```toml
[bootstrap.packages]
"apt:libgtk-3-dev" = "latest"
"brew:cmake" = { version = "latest", os = "macos" }
"winget:Kitware.CMake" = "latest"
```

mise skips a package manager that the machine does not have. mise can
install Homebrew on Linux, so give a Homebrew entry `os = "macos"`.

| Input | Default | Use |
| --- | --- | --- |
| `working-directory` | `.` | The folder of the mise config. |
| `packages` | `true` | `false` installs no packages. |
| `locked` | `auto` | mise's `--locked`. `auto` uses it when `mise.lock` exists. |
| `mise-version` | `latest` | The mise release, for a machine without mise. |

The action also works on GitHub's runners.

## Baked tools and packages

The setup action writes a line in the job's log for each tool and package:

- `HOMECI tool flutter@3.47.6`
- `HOMECI package apt:libgtk-3-dev`
- `HOMECI tool android-ndk@VERSION`. A job that installs the Android NDK
  writes this line itself.

After the job, home-ci reads these lines and records them in `tools.json`.
The next rebuild installs them in the image. If an entry does not install,
the build continues, and jobs install it. `status` shows the record.

## Rebuilds

home-ci rebuilds each image every 5 weeks, at night, to get the updates.

- Each image has its own week. Each host has a night of the week.
- The rebuild starts between 01:00 and 06:00, when no job waits.
- `install` selects the host's week and night at random. Two hosts that
  serve the same image then rebuild it on different nights.
- Press **1** (Manage images), then **4** (Rebuild schedule) to see the
  dates, change the day, or change the weekly rotation. The menu previews
  the new dates before it saves the settings. Each day is in local time,
  from 01:00 to 06:00 in the morning of that day. The controller reads the
  new schedule at its next maintenance check; current jobs and builds
  continue. A newly due image can rebuild in the next maintenance window.
- **4** (Status and logs), then **1** (Detailed host status), and `status`
  also show the next rebuild of each image.
- The old image serves jobs until the new image is ready. If a rebuild
  fails, home-ci tries again after 6 hours or more.
- A build that stops making progress for one hour fails.

Press **1** (Manage images) in the main menu. Commands:

- `check-updates` (Manage images, **2**): compares each image with its source. It
  downloads no image.
- `refresh-due` (offered after Manage images, **2**): rebuilds the images with a new source, a
  changed recipe or a rebuild that is due.
- `refresh IMAGE` (Manage images, **3**): rebuilds one image now.
