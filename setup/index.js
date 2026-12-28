// The job setup of home-ci (README.md, Set up a job). It has no dependencies,
// so it runs on the runner's own Node.js, on home-ci's images and on
// GitHub's.
"use strict";

const { execFileSync } = require("node:child_process");
const crypto = require("node:crypto");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

// Tool options that choose where and when a tool applies, not how it installs.
const PLACEMENT_OPTIONS = new Set(["os", "depends", "install_env", "lazy", "lazy_bins", "auto_update", "postinstall", "preuninstall", "postuninstall"]);

function input(name, fallback) {
  const value = (process.env[`INPUT_${name.toUpperCase()}`] || "").trim();
  return value || fallback;
}

function which(name) {
  const file = process.platform === "win32" ? `${name}.exe` : name;
  for (const folder of (process.env.PATH || "").split(path.delimiter)) {
    const candidate = folder && path.join(folder, file);
    if (candidate && fs.existsSync(candidate) && fs.statSync(candidate).isFile()) return candidate;
  }
  return null;
}

function appendFile(variable, text) {
  if (process.env[variable]) fs.appendFileSync(process.env[variable], text);
}

function exportVariable(name, value) {
  const delimiter = `HOMECI_${crypto.randomUUID()}`;
  appendFile("GITHUB_ENV", `${name}<<${delimiter}${os.EOL}${value}${os.EOL}${delimiter}${os.EOL}`);
}

function group(title, action) {
  console.log(`::group::${title}`);
  try {
    return action();
  } finally {
    console.log("::endgroup::");
  }
}

async function download(url) {
  for (let attempt = 1; ; attempt++) {
    try {
      const response = await fetch(url, { headers: { "User-Agent": "home-ci-setup" } });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      return Buffer.from(await response.arrayBuffer());
    } catch (error) {
      if (attempt === 3) throw new Error(`${url}: ${error.message}`);
      await new Promise((resolve) => setTimeout(resolve, 5000 * attempt));
    }
  }
}

// The release's SHA256SUMS.txt names each file with its version and gives
// its digest, so this needs no GitHub API call, which has a low rate limit
// without a token.
async function installMise(version) {
  const platform = { linux: "linux", darwin: "macos", win32: "windows" }[process.platform];
  const arch = { x64: "x64", arm64: "arm64" }[process.arch];
  if (!platform || !arch) throw new Error(`mise has no release for ${process.platform} ${process.arch}`);
  const releases = "https://github.com/jdx/mise/releases";
  const tag = version === "latest" ? "latest/download" : `download/v${version.replace(/^v/, "")}`;
  const sums = (await download(`${releases}/${tag}/SHASUMS256.txt`)).toString("utf8");
  const suffix = { linux: `-linux-${arch}`, macos: `-macos-${arch}.tar.gz`, windows: `-windows-${arch}.zip` }[platform];
  const entry = sums.split("\n").map((line) => line.trim().split(/\s+/))
    .find(([, file]) => /^\.\/mise-v[0-9][0-9.]*-/.test(file || "") && file.endsWith(suffix));
  if (!entry) throw new Error(`The mise release ${version} has no file *${suffix}`);
  const [digest, file] = [entry[0], entry[1].slice(2)];
  const release = file.match(/^mise-v([0-9.]+)-/)[1];
  const data = await download(`${releases}/download/v${release}/${file}`);
  const actual = crypto.createHash("sha256").update(data).digest("hex");
  if (actual !== digest) throw new Error(`${file} has SHA-256 ${actual}, not ${digest}`);

  const root = path.join(process.env.RUNNER_TOOL_CACHE || process.env.RUNNER_TEMP || os.tmpdir(),
    "home-ci-mise", release, arch);
  const bin = path.join(root, "mise", "bin");
  fs.mkdirSync(bin, { recursive: true });
  if (platform === "linux") {
    fs.writeFileSync(path.join(bin, "mise"), data, { mode: 0o755 });
  } else {
    const archive = path.join(root, file);
    fs.writeFileSync(archive, data);
    // Windows' own tar reads zip files; Git's tar, which can come first in
    // PATH, does not.
    const tar = platform === "windows" ? path.join(process.env.SystemRoot, "System32", "tar.exe") : "tar";
    execFileSync(tar, ["-xf", archive, "-C", root], { stdio: "inherit" });
    fs.rmSync(archive);
  }
  return path.join(bin, platform === "windows" ? "mise.exe" : "mise");
}

function packageEntries(status) {
  const entries = [];
  for (const [manager, info] of Object.entries(status)) {
    if (!info.available) continue;
    for (const item of info.packages || []) entries.push({ manager, ...item });
  }
  return entries;
}

// The options only make the record exact, so a tool whose options mise does
// not give is recorded without them.
function formatOptions(options, tool) {
  const pairs = Object.entries(options)
    .map(([name, value]) => [name, tool === "rust" && ["targets", "components"].includes(name)
      && Array.isArray(value) && value.every((item) => typeof item === "string") ? value.join(",") : value])
    .filter(([name, value]) => (tool !== "rust" || ["profile", "components", "targets"].includes(name))
      && !PLACEMENT_OPTIONS.has(name)
      && (["string", "number", "boolean"].includes(typeof value) || Array.isArray(value)) && value.length !== 0)
    .map(([name, value]) => `${name}=${JSON.stringify(value)}`);
  return pairs.length ? `[${pairs.join(",")}]` : "";
}

function toolInfo(mise, tool) {
  try {
    return JSON.parse(mise(["tool", tool, "--json"]));
  } catch (error) {
    return {};
  }
}

// The options that mise.lock holds for each tool and version, keyed
// "tool@version". They include those that mise took from a version file, such
// as the components and targets of rust-toolchain.toml, which `mise tool`
// does not give. mise writes each version as a [[tools.NAME]] table, followed
// by its [tools.NAME.options] table.
function lockedOptions(file) {
  const result = new Map();
  let text;
  try {
    text = fs.readFileSync(file, "utf8");
  } catch (error) {
    return result;
  }
  // A value that is not plain JSON, such as a TOML literal string, is left out.
  const parse = (value) => {
    try {
      return { value: JSON.parse(value) };
    } catch (error) {
      return null;
    }
  };
  const key = (name) => (name.startsWith('"') ? parse(name)?.value : name);
  let entry = null;
  let table = null;
  for (const line of text.split(/\r?\n/).map((item) => item.trim())) {
    let match;
    if ((match = line.match(/^\[\[tools\.(.+)\]\]$/))) {
      entry = { tool: key(match[1]), options: {} };
      table = "version";
    } else if (entry && (match = line.match(/^\[tools\.(.+)\.options\]$/)) && key(match[1]) === entry.tool) {
      table = "options";
    } else if (line.startsWith("[")) {
      table = null;
    } else if (table && (match = line.match(/^([A-Za-z0-9_-]+)\s*=\s*(.+)$/))) {
      const parsed = parse(match[2]);
      if (!parsed) continue;
      if (table === "version" && match[1] === "version") {
        const id = `${entry.tool}@${parsed.value}`;
        result.set(id, result.has(id) ? null : entry.options);
      }
      if (table === "options") entry.options[match[1]] = parsed.value;
    }
  }
  return result;
}

async function main() {
  const folder = path.resolve(process.env.GITHUB_WORKSPACE || ".", input("working-directory", "."));
  let program = which("mise");
  if (!program) {
    console.log("::group::Install mise");
    try {
      program = await installMise(input("mise-version", "latest"));
    } finally {
      console.log("::endgroup::");
    }
    appendFile("GITHUB_PATH", path.dirname(program) + os.EOL);
  }
  // CI makes mise trust the checkout's config.
  const options = { cwd: folder, env: { ...process.env, CI: "true" } };
  const mise = (args) => execFileSync(program, args, { ...options, encoding: "utf8", maxBuffer: 64 << 20,
    stdio: ["ignore", "pipe", "inherit"] });
  const show = (args) => execFileSync(program, args, { ...options, stdio: "inherit" });
  show(["--version"]);

  // Packages first, because a tool can build against one.
  let packages = [];
  if (input("packages", "true") === "true") {
    const status = () => {
      try {
        return packageEntries(JSON.parse(mise(["bootstrap", "packages", "status", "--json"]) || "{}"));
      } catch (error) {
        throw new Error(`${error.message}. A mise older than 2026.11 has no [bootstrap.packages]: ` +
          "update mise, or set the input packages to false");
      }
    };
    packages = status();
    if (packages.some((item) => item.desired_state === "present" && item.state !== "installed")) {
      group("Install packages", () => show(["bootstrap", "packages", "apply", "--yes"]));
      packages = status();
    }
  }

  // Let mise select the active configuration, including MISE_ENV overlays.
  // Each root configuration has its own lockfile.
  const configs = JSON.parse(mise(["config", "ls", "--json"]))
    .map((entry) => entry.path)
    .filter((file) => path.dirname(file) === folder && /^\.?mise(?:\.[^.]+)*\.toml$/.test(path.basename(file)));
  const lockPath = path.join(folder, "mise.lock");
  const configLock = (file) => configs.includes(file)
    ? path.join(folder, path.basename(file).replace(/^\.mise/, "mise").replace(/\.toml$/, ".lock"))
    : lockPath;
  const lockPaths = [...new Set([lockPath, ...configs.map(configLock)])];
  const lockfile = lockPaths.some((file) => fs.existsSync(file));
  const locked = { true: true, false: false }[input("locked", "auto")] ?? lockfile;
  group("Install tools", () => show(["install", ...(locked ? ["--locked"] : [])]));

  const variables = JSON.parse(mise(["env", "--json"]));
  for (const [name, value] of Object.entries(variables)) {
    if (name.toUpperCase() !== "PATH" && process.env[name] !== value) exportVariable(name, value);
  }
  // The runner puts the last line of GITHUB_PATH first.
  const paths = mise(["env", "--paths"]).split(/\r?\n/).filter(Boolean);
  appendFile("GITHUB_PATH", paths.reverse().map((entry) => entry + os.EOL).join(""));

  // home-ci reads these lines from the job's log, and the next refresh of
  // the image bakes what they name (README.md, Baked tools and packages).
  for (const item of packages) {
    if (item.desired_state !== "present" || item.state !== "installed") continue;
    const pin = item.requested_version && item.requested_version !== "latest" ? `=${item.requested_version}` : "";
    console.log(`HOMECI package ${item.manager}:${item.package}${pin}`);
  }
  const tools = JSON.parse(mise(["ls", "--current", "--installed", "--json"]));
  let lockOptions;
  const active = Object.entries(tools).map(([tool, versions]) =>
    [tool, versions.filter((version) => version.active && version.installed)]);
  // mise tool only returns the first active version's options. Obtain per-version
  // options from mise itself, without changing the project's version requests.
  const multiple = active.filter(([, versions]) => versions.length > 1).map(([tool]) => tool);
  if (multiple.length && !lockPaths.some((file) => fs.existsSync(file))) {
    const platform = { linux: "linux", darwin: "macos", win32: "windows" }[process.platform];
    try {
      // Only lock the requested tools, for this platform. Never replace a
      // project's lockfile, and do not leave a new lockfile in the checkout.
      if (platform && configs.length) {
        show(["lock", "--platform", `${platform}-${process.arch}`, ...multiple]);
        lockOptions = new Map(lockPaths.map((file) => [file, lockedOptions(file)]));
      }
    } catch (error) {
      console.log("::warning::Could not obtain per-version tool options from mise.");
    } finally {
      for (const file of lockPaths) if (fs.existsSync(file)) fs.rmSync(file);
    }
  }
  lockOptions ??= new Map(lockPaths.map((file) => [file, lockedOptions(file)]));
  for (const [tool, versions] of active) {
    const info = toolInfo(mise, tool);
    for (const version of versions) {
      const id = `${tool}@${version.version}`;
      const locked = lockOptions.get(configLock(version.source?.path))?.get(id) || {};
      // The order of mise ls is not necessarily the config order. Only the
      // version named first by mise tool gets its configured options.
      const configured = info.active_versions?.[0] === version.version ||
        (!info.active_versions?.length && versions.length === 1) ? info.tool_options || {} : {};
      const extra = formatOptions({ ...locked, ...configured }, tool);
      console.log(`HOMECI tool ${tool}${extra}@${version.version}`);
    }
  }
}

main().catch((error) => {
  console.log(`::error::${error.message}`);
  process.exitCode = 1;
});
