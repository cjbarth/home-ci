# Images

## What an image contains

An image has only what most builds need:

- the operating system and its updates;
- Git and a C and C++ compiler: build-essential on Ubuntu, Xcode on macOS,
  the Visual Studio Build Tools on Windows;
- the package manager: apt on Ubuntu, Homebrew on macOS, winget on Windows;
- [mise](https://mise.jdx.dev) (Ubuntu uses the official standalone release);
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
  `sudo -u "$HOMECI_JOB_USER" -H xcodebuild -downloadPlatform visionOS`, or
  name it in the repository's mise config (Xcode platforms and components).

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
| `locked` | `auto` | mise's `--locked`. `auto` uses it when an active project config has a lockfile. |
| `mise-version` | `latest` | The mise release, for a machine without mise. |

For job-specific tools, set `MISE_ENV` in the job's `env` section. For
example, `MISE_ENV: test` selects `mise.test.toml` in addition to `mise.toml`.
The action reads the active configuration and its lockfiles from mise.

The action also works on GitHub's runners.

## Xcode platforms and components

The [mise-xcode](https://github.com/qasim/mise-xcode) plugin, version 2.2.0
or later, installs the platforms and components that a job needs:

```toml
[plugins]
xcode = "https://github.com/qasim/mise-xcode"

[tools.xcode]
version = "{{ get_env(name='HOMECI_XCODE', default='latest') }}"
os = ["macos"]
platforms = ["iOS", "visionOS"]
components = ["metalToolchain"]
```

The next rebuild adds them to the image. You need no Apple ID.

Copy the `version` line as it is. The image sets `HOMECI_XCODE` to the version
of its Xcode, so the config stays correct when a rebuild gets a newer Xcode. On
other computers, the line selects the latest Xcode.

Do not write a version number. The image has only one Xcode. The plugin must
download any other version, and that needs an Apple ID, so the job fails.

## Baked tools and packages

The setup action writes a line in the job's log for each tool and package:

- `HOMECI tool flutter@3.47.6`
- `HOMECI package apt:libgtk-3-dev`
- `HOMECI tool android-ndk@VERSION`. A job that installs the Android NDK
  writes this line itself.

After the job, home-ci reads these lines and records them in `tools.json`.
The next rebuild installs them in the image. Each tool can have multiple
versions. Home-ci combines Rust targets and components for each version.
The setup action uses mise lock data for per-version options. If necessary,
it makes a temporary lockfile for tools with multiple versions.

If an entry does not install,
the build continues, and jobs install it. `status` shows how many entries
each image has. Press **4** (Status and logs), then **3** (Image tools and
packages). Select an image to see the exact tools, versions and packages
that its next rebuild will try to install.

## Rebuilds

home-ci rebuilds each image every 5 weeks to get the updates.

- Each image has its own week. Each host has a day of the week.
- The rebuild is due at 01:00 local time. The current job finishes first.
  The rebuild then starts before the controller starts another job.
- If the host is off or busy at 01:00, the rebuild stays due.
- `install` selects the host's week and day at random. Two hosts that
  serve the same image then rebuild it on different days.
- Press **1** (Manage images), then **4** (Rebuild schedule) to see
  the dates and change the day or weekly rotation. The menu previews
  the dates before it saves the settings. The controller reads the
  settings before it starts its next job or rebuild.
- Press **4** (Status and logs), then **1** (Detailed host status) to
  see the next rebuild of each image.
- If a scheduled rebuild fails, home-ci keeps the old disk, if present,
  and tries again after 6 hours. Jobs for that image wait until the
  rebuild succeeds. Other images can serve jobs between attempts.
- A changed recipe or new source does not change the scheduled date.
  To rebuild sooner, use Check for updates or select an image to rebuild.
- A build that stops making progress for one hour fails.

Press **1** (Manage images) in the main menu. Commands:

- `check-updates` (Manage images, **2**): compares each image with its source. It
  downloads no image.
- `refresh-due` (offered after Manage images, **2**): rebuilds the images with a new source, a
  changed recipe or a rebuild that is due.
- `refresh IMAGE` (Manage images, **3**): rebuilds one image now.
