#!/usr/bin/env node
// Offline deployment helper for Kudabox.
// Uses only Node.js built-ins (Node >= 18), no npm dependencies and no network calls.

import { spawn, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const scriptPath = fileURLToPath(import.meta.url);
const scriptDir = path.dirname(scriptPath);
const repoRoot = path.resolve(scriptDir, '..');

const runtimeDir = path.join(repoRoot, '.kudabox-offline');
const binDir = path.join(runtimeDir, 'bin');
const pgdataDir = path.join(runtimeDir, 'pgdata');
const pgdataContainerDir = path.join(runtimeDir, 'pgdata-container');
const pgSocketDir = path.join(runtimeDir, 'pgsocket');
const mockDataDir = path.join(runtimeDir, 'mock1c');
const photosDir = path.join(runtimeDir, 'photos');
const logsDir = path.join(runtimeDir, 'logs');
const runDir = path.join(runtimeDir, 'run');
const stateFile = path.join(runDir, 'state.json');

const appBin = path.join(binDir, 'kudabox');
const mockBin = path.join(binDir, 'mock1c');
const appLog = path.join(logsDir, 'app.log');
const mockLog = path.join(logsDir, 'mock1c.log');
const pgLog = path.join(logsDir, 'postgres.log');

const DB_NAME = 'kudabox';
const DB_USER = 'kudabox';
const DB_PASSWORD = 'kudabox';
const PG_IMAGE = 'postgres:16-alpine';
const PG_TOOLS = ['initdb', 'pg_ctl', 'createdb', 'psql', 'pg_isready'];
const CONTAINER_NAME_PREFIX = 'kudabox-offline-pg-';

const paths = {
  repoRoot,
  runtimeDir,
  binDir,
  appBin,
  mockBin,
  pgdata: pgdataDir,
  pgdataContainer: pgdataContainerDir,
  pgsocket: pgSocketDir,
  mock1c: mockDataDir,
  photos: photosDir,
  logs: logsDir,
  logsDir,
  run: runDir,
  state: stateFile,
  appLog,
  mockLog,
  pgLog,
};

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function printUsage() {
  console.log(`Usage: node scripts/deploy.mjs <command>

Commands:
  up       Build offline binaries and start PostgreSQL, mock-1C and Kudabox
  down     Stop the managed stack (data directories are kept)
  status   Show component state and URLs; exits 0 only when the app is ready
  logs     Print the last 80 lines of app, mock-1C and PostgreSQL logs
  smoke    Run scripts/smoke.sh against the running stack (needs DEMO_PASSWORD)

Aliases via npm: npm run deploy | up | hub | down | status | logs | smoke`);
}

function parsePort(name, fallbackValue) {
  const raw = process.env[name];
  const value = raw === undefined ? fallbackValue : String(raw).trim();
  if (!/^\d+$/.test(value)) {
    throw new Error(`${name} must be an integer between 1 and 65535 (got ${JSON.stringify(raw ?? fallbackValue)})`);
  }
  const port = Number(value);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error(`${name} must be an integer between 1 and 65535 (got ${JSON.stringify(raw ?? fallbackValue)})`);
  }
  return port;
}

function connectHostFor(host) {
  if (host === '0.0.0.0' || host === '::' || host === '[::]' || host === 'localhost') {
    return '127.0.0.1';
  }
  return host.replace(/^\[|\]$/g, '');
}

function formatAddress(host, port) {
  const h = host.includes(':') && !host.startsWith('[') ? `[${host}]` : host;
  return `${h}:${port}`;
}

function formatUrl(host, port) {
  const h = connectHostFor(host);
  const urlHost = h.includes(':') ? `[${h}]` : h;
  return `http://${urlHost}:${port}`;
}

function loadConfig() {
  const appPort = parsePort('APP_PORT', '8080');
  const pgPort = parsePort('PG_PORT', '55432');
  const mock1cPort = parsePort('MOCK1C_PORT', '18081');
  const host = String(process.env.HOST ?? '127.0.0.1').trim();
  if (!host) {
    throw new Error('HOST must not be empty');
  }
  if (/[\s/]/.test(host) || host.includes('://')) {
    throw new Error(`HOST must be a hostname or IP address without scheme or path (got ${JSON.stringify(host)})`);
  }
  if (new Set([appPort, pgPort, mock1cPort]).size !== 3) {
    throw new Error(
      `APP_PORT, PG_PORT and MOCK1C_PORT must be distinct (got ${appPort}, ${pgPort}, ${mock1cPort})`,
    );
  }
  return {
    appPort,
    pgPort,
    mock1cPort,
    host,
    connectHost: connectHostFor(host),
  };
}

function ensureRuntimeDirs() {
  for (const dir of [runtimeDir, binDir, pgSocketDir, mockDataDir, photosDir, logsDir, runDir]) {
    fs.mkdirSync(dir, { recursive: true });
  }
}

function readJsonFile(file) {
  try {
    return JSON.parse(fs.readFileSync(file, 'utf8'));
  } catch {
    return null;
  }
}

function readState() {
  const state = readJsonFile(stateFile);
  if (!state || typeof state !== 'object' || Array.isArray(state)) {
    return null;
  }
  return state;
}

function writeState(state) {
  fs.mkdirSync(runDir, { recursive: true });
  state.updatedAt = new Date().toISOString();
  const tmpFile = `${stateFile}.tmp`;
  fs.writeFileSync(tmpFile, `${JSON.stringify(state, null, 2)}\n`);
  fs.renameSync(tmpFile, stateFile);
}

function removeStateQuiet() {
  try {
    fs.unlinkSync(stateFile);
  } catch (err) {
    if (err.code !== 'ENOENT') throw err;
  }
}

function tailLines(file, count) {
  try {
    const text = fs.readFileSync(file, 'utf8');
    const lines = text.split(/\r?\n/);
    if (lines.length > 0 && lines[lines.length - 1] === '') {
      lines.pop();
    }
    return lines.slice(-count).join('\n');
  } catch {
    return '';
  }
}

function logTailBlock(file, count = 40) {
  const tail = tailLines(file, count);
  if (!tail) {
    return `\n(no log output available at ${file})`;
  }
  return `\n--- last ${count} lines of ${file} ---\n${tail}`;
}

function isExecutableFile(file) {
  try {
    const stat = fs.statSync(file);
    if (!stat.isFile()) return false;
    fs.accessSync(file, fs.constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function findExecutable(name) {
  const pathValue = process.env.PATH || '';
  for (const dir of pathValue.split(path.delimiter)) {
    if (!dir) continue;
    const candidate = path.join(dir, name);
    if (isExecutableFile(candidate)) {
      return candidate;
    }
  }
  return null;
}

function sanitizeArg(value) {
  return String(value)
    .replace(/(PASSWORD[^=]*=)[^\s]*/gi, '$1***')
    .replace(/(postgres:\/\/[^:/]+:)[^@]+@/gi, '$1***@');
}

function formatCommand(cmd, args) {
  return [cmd, ...args.map(sanitizeArg)].join(' ');
}

function formatCmdResult(cmd, args, res) {
  const parts = [`Command failed: ${formatCommand(cmd, args)}`];
  if (res.error) parts.push(res.error.message);
  if (res.signal) parts.push(`signal: ${res.signal}`);
  if (typeof res.status === 'number') parts.push(`exit code: ${res.status}`);
  if (res.stdout && res.stdout.trim()) parts.push(`stdout:\n${res.stdout.trim()}`);
  if (res.stderr && res.stderr.trim()) parts.push(`stderr:\n${res.stderr.trim()}`);
  return parts.join('\n');
}

function runCapture(cmd, args, opts = {}) {
  const res = spawnSync(cmd, args, {
    cwd: opts.cwd ?? repoRoot,
    env: opts.env ?? process.env,
    encoding: 'utf8',
    timeout: opts.timeout ?? 30000,
    maxBuffer: 20 * 1024 * 1024,
  });
  return {
    status: res.status,
    signal: res.signal,
    stdout: res.stdout ?? '',
    stderr: res.stderr ?? '',
    error: res.error,
  };
}

function runChecked(label, cmd, args, opts = {}) {
  const res = runCapture(cmd, args, opts);
  if (res.error || res.status !== 0) {
    throw new Error(`${label} failed.\n${formatCmdResult(cmd, args, res)}`);
  }
  return res;
}

function isPidAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 1) return false;
  try {
    process.kill(pid, 0);
  } catch (err) {
    return err.code === 'EPERM';
  }
  // Treat zombies as not running.
  try {
    const stat = fs.readFileSync(`/proc/${pid}/stat`, 'utf8');
    const match = stat.match(/\)\s+(\S)/);
    if (match && match[1] === 'Z') return false;
  } catch {
    // /proc may be unavailable; trust kill(0).
  }
  return true;
}

function readCmdline(pid) {
  try {
    return fs
      .readFileSync(`/proc/${pid}/cmdline`, 'utf8')
      .split('\0')
      .filter(Boolean)
      .join(' ');
  } catch {
    return null;
  }
}

function pidMatches(pid, expectedPath, expectedName) {
  if (!isPidAlive(pid)) return false;
  if (process.platform !== 'linux') return false;
  const cmdline = readCmdline(pid);
  if (!cmdline) return false;
  if (expectedPath && cmdline.includes(expectedPath)) return true;
  return Boolean(expectedName && cmdline.includes(expectedName));
}

async function terminatePid(pid, label, expectedPath, expectedName, timeoutMs = 6000) {
  if (!isPidAlive(pid)) return false;
  if (!pidMatches(pid, expectedPath, expectedName)) {
    console.warn(
      `Warning: PID ${pid} recorded for ${label} is alive but does not match ${expectedPath || expectedName}; not killing it.`,
    );
    return false;
  }
  try {
    process.kill(pid, 'SIGTERM');
  } catch (err) {
    if (err.code === 'ESRCH') return false;
    throw err;
  }
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (!isPidAlive(pid)) return true;
    await sleep(150);
  }
  if (pidMatches(pid, expectedPath, expectedName)) {
    console.warn(`Warning: ${label} (PID ${pid}) did not stop after SIGTERM; sending SIGKILL.`);
    try {
      process.kill(pid, 'SIGKILL');
    } catch (err) {
      if (err.code !== 'ESRCH') throw err;
    }
    for (let i = 0; i < 20; i += 1) {
      if (!isPidAlive(pid)) break;
      await sleep(100);
    }
  }
  return !isPidAlive(pid);
}

function httpGet(url, timeoutMs = 1500) {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (value) => {
      if (settled) return;
      settled = true;
      resolve(value);
    };
    let req;
    try {
      req = http.get(url, { timeout: timeoutMs, headers: { connection: 'close' } }, (res) => {
        let body = '';
        res.setEncoding('utf8');
        res.on('data', (chunk) => {
          body += chunk;
        });
        res.on('end', () => finish({ ok: true, status: res.statusCode, body }));
        res.on('error', (err) => finish({ ok: false, error: err.message }));
      });
    } catch (err) {
      finish({ ok: false, error: err.message });
      return;
    }
    req.on('timeout', () => req.destroy(new Error('timeout')));
    req.on('error', (err) => finish({ ok: false, error: err.message }));
  });
}

function canConnectTcp(host, port, timeoutMs = 1000) {
  return new Promise((resolve) => {
    let settled = false;
    const socket = net.createConnection({ host, port });
    const finish = (ok) => {
      if (settled) return;
      settled = true;
      socket.destroy();
      resolve(ok);
    };
    socket.setTimeout(timeoutMs);
    socket.once('connect', () => finish(true));
    socket.once('timeout', () => finish(false));
    socket.once('error', () => finish(false));
  });
}

async function waitForHttp({
  label,
  url,
  timeoutMs,
  requireJsonOk = false,
  pid = null,
  expectedPath = null,
  expectedName = null,
  logFile = null,
}) {
  const deadline = Date.now() + timeoutMs;
  let last = 'no response';
  while (Date.now() < deadline) {
    if (pid && !pidMatches(pid, expectedPath, expectedName)) {
      throw new Error(
        `${label} process (PID ${pid}) exited before becoming ready at ${url}.${logFile ? logTailBlock(logFile) : ''}`,
      );
    }
    const remaining = Math.max(200, deadline - Date.now());
    const res = await httpGet(url, Math.min(1500, remaining));
    if (res.ok) {
      if (!requireJsonOk) {
        if (res.status === 200) return res;
        last = `HTTP ${res.status}`;
      } else if (res.status === 200) {
        try {
          const parsed = JSON.parse(res.body);
          if (parsed && parsed.status === 'ok') return res;
          last = `HTTP 200 with unexpected body: ${res.body.trim().slice(0, 200)}`;
        } catch {
          last = `HTTP 200 with invalid JSON: ${res.body.trim().slice(0, 200)}`;
        }
      } else {
        last = `HTTP ${res.status}`;
      }
    } else {
      last = res.error || 'request failed';
    }
    await sleep(250);
  }
  throw new Error(
    `${label} did not become ready at ${url} within ${timeoutMs}ms (last: ${last}).${logFile ? logTailBlock(logFile) : ''}`,
  );
}

function checkPortFree(host, port, label, envName) {
  return new Promise((resolve, reject) => {
    let settled = false;
    const server = net.createServer();
    const fail = (message) => {
      if (settled) return;
      settled = true;
      reject(new Error(message));
    };
    server.once('error', (err) => {
      if (err.code === 'EADDRINUSE') {
        fail(`Port ${port} for ${label} is already in use on ${host}. Stop that process or set ${envName} to a free port.`);
      } else {
        fail(`Cannot check whether port ${port} for ${label} is free on ${host}: ${err.message}`);
      }
    });
    server.listen({ host, port, exclusive: true }, () => {
      if (settled) return;
      server.close(() => {
        if (settled) return;
        settled = true;
        resolve();
      });
    });
  });
}

async function checkPortsAvailable(config) {
  const bindHost = config.host === 'localhost' ? '127.0.0.1' : config.host;
  await checkPortFree(bindHost, config.appPort, 'Kudabox app', 'APP_PORT');
  await checkPortFree(bindHost, config.mock1cPort, 'mock-1C', 'MOCK1C_PORT');
  await checkPortFree('127.0.0.1', config.pgPort, 'PostgreSQL', 'PG_PORT');
}

function resolveSystemPg() {
  if (process.env.PG_BIN_DIR) {
    const dir = path.resolve(process.env.PG_BIN_DIR);
    if (!fs.existsSync(dir)) {
      throw new Error(`PG_BIN_DIR does not exist: ${dir}`);
    }
    const tools = {};
    const missing = [];
    for (const tool of PG_TOOLS) {
      const candidate = path.join(dir, tool);
      if (isExecutableFile(candidate)) {
        tools[tool] = candidate;
      } else {
        missing.push(tool);
      }
    }
    if (missing.length > 0) {
      throw new Error(`PG_BIN_DIR=${dir} is missing executable PostgreSQL tools: ${missing.join(', ')}`);
    }
    return { mode: 'system', binDir: dir, tools };
  }

  const tools = {};
  const missing = [];
  for (const tool of PG_TOOLS) {
    const candidate = findExecutable(tool);
    if (candidate) {
      tools[tool] = candidate;
    } else {
      missing.push(tool);
    }
  }
  if (missing.length > 0) {
    return { mode: 'none', missing };
  }
  return { mode: 'system', binDir: path.dirname(tools.initdb), tools };
}

function resolveContainerPg() {
  const tried = [];
  for (const runtimeName of ['podman', 'docker']) {
    const runtimePath = findExecutable(runtimeName);
    if (!runtimePath) {
      tried.push(`${runtimeName}: not found in PATH`);
      continue;
    }
    const args =
      runtimeName === 'podman' ? ['image', 'exists', PG_IMAGE] : ['image', 'inspect', PG_IMAGE];
    const res = runCapture(runtimePath, args, { timeout: 15000 });
    if (!res.error && res.status === 0) {
      return { mode: 'container', runtimeName, runtimePath, image: PG_IMAGE };
    }
    const detail = (res.stderr || res.stdout || res.error?.message || '').trim().split(/\r?\n/)[0];
    tried.push(
      `${runtimeName}: local image ${PG_IMAGE} not available${detail ? ` (${detail})` : ''}`,
    );
  }
  return { mode: 'none', tried };
}

function resolvePgPlan() {
  const system = resolveSystemPg();
  const isRoot = typeof process.getuid === 'function' && process.getuid() === 0;

  if (system.mode === 'system' && !isRoot) {
    return system;
  }

  const container = resolveContainerPg();
  if (container.mode === 'container') {
    if (system.mode === 'system' && isRoot) {
      console.log('Running as root: using cached PostgreSQL container image instead of system initdb.');
    }
    return container;
  }

  const lines = ['No usable local PostgreSQL backend found for offline deploy.'];
  if (system.mode === 'none') {
    lines.push(`Missing system PostgreSQL tools in PATH: ${system.missing.join(', ')}. Install them or set PG_BIN_DIR.`);
  } else if (isRoot) {
    lines.push('System PostgreSQL refuses to run as root; run as a non-root user or use a cached container image.');
  } else {
    lines.push(`System PostgreSQL binaries found at ${system.binDir}.`);
  }
  if (container.tried && container.tried.length > 0) {
    lines.push(`Container fallback checks: ${container.tried.join('; ')}.`);
  }
  lines.push(
    `Offline deploy never pulls images. To use the container fallback, pre-load ${PG_IMAGE} into podman or docker (for example: podman load < postgres16-alpine.tar).`,
  );
  throw new Error(lines.join('\n'));
}

function buildBinaries() {
  const vendorDir = path.join(repoRoot, 'vendor');
  if (!fs.existsSync(vendorDir)) {
    throw new Error(
      `Offline build requires vendored Go dependencies at ${vendorDir}. Generate/restore vendor/ first; no network fetch is attempted.`,
    );
  }
  fs.mkdirSync(binDir, { recursive: true });
  const offlineEnv = {
    ...process.env,
    GOPROXY: 'off',
    GOSUMDB: 'off',
    GOTOOLCHAIN: 'local',
    GOFLAGS: '-mod=vendor',
    CGO_ENABLED: '0',
  };
  const targets = [
    { name: 'kudabox', pkg: './cmd/kudabox', out: appBin },
    { name: 'mock1c', pkg: './cmd/mock1c', out: mockBin },
  ];
  for (const target of targets) {
    console.log(`Building ${target.name} offline (vendored, CGO disabled)...`);
    const args = ['build', '-trimpath', '-ldflags=-s -w', '-o', target.out, target.pkg];
    const res = runCapture('go', args, {
      cwd: repoRoot,
      env: offlineEnv,
      timeout: 300000,
    });
    if (res.error || res.status !== 0) {
      const hint =
        res.error && res.error.code === 'ENOENT'
          ? '\nGo toolchain was not found in PATH. Install Go 1.27.5; offline deploy never downloads a toolchain.'
          : '';
      throw new Error(`Offline build of ${target.name} failed.${hint}\n${formatCmdResult('go', args, res)}`);
    }
  }
}

function pgCtlPathFromState(state) {
  const stored = state?.pg?.tools?.pg_ctl || state?.pg?.pgCtlPath;
  if (stored && isExecutableFile(stored)) {
    return stored;
  }
  try {
    const plan = resolveSystemPg();
    if (plan.mode === 'system') return plan.tools.pg_ctl;
  } catch {
    // Ignore invalid PG_BIN_DIR when resolving fallbacks; caller reports a warning.
  }
  return null;
}

function pgIsReadyPathFromState(state) {
  const stored = state?.pg?.tools?.pg_isready;
  if (stored && isExecutableFile(stored)) {
    return stored;
  }
  return findExecutable('pg_isready');
}

function safeSystemPgDataDir(state) {
  const candidate = state?.pg?.dataDir;
  if (candidate && path.resolve(candidate) === path.resolve(pgdataDir)) {
    return candidate;
  }
  return pgdataDir;
}

function systemPgRunning(pgCtl, dataDir) {
  if (!fs.existsSync(path.join(dataDir, 'PG_VERSION'))) return false;
  const res = runCapture(pgCtl, ['-D', dataDir, 'status'], { timeout: 10000 });
  return !res.error && res.status === 0;
}

function stopSystemPg(pgCtl, dataDir, { verbose = false } = {}) {
  if (!fs.existsSync(path.join(dataDir, 'PG_VERSION'))) return false;
  if (!systemPgRunning(pgCtl, dataDir)) return false;
  if (verbose) console.log('Stopping PostgreSQL...');
  const args = ['-D', dataDir, '-m', 'fast', '-w', '-t', '30', 'stop'];
  const res = runCapture(pgCtl, args, { timeout: 45000 });
  if (res.error || res.status !== 0) {
    if (!systemPgRunning(pgCtl, dataDir)) return true;
    throw new Error(`Failed to stop PostgreSQL.\n${formatCmdResult(pgCtl, args, res)}`);
  }
  return true;
}

function containerNameFor(pgPort) {
  return `${CONTAINER_NAME_PREFIX}${pgPort}`;
}

function removeManagedContainer(runtimePath, name, { verbose = false } = {}) {
  if (!runtimePath || !name || !name.startsWith(CONTAINER_NAME_PREFIX)) return false;
  const res = runCapture(runtimePath, ['rm', '-f', name], { timeout: 30000 });
  const removed = !res.error && res.status === 0;
  if (removed && verbose) console.log(`Removed leftover PostgreSQL container ${name}.`);
  return removed;
}

function stopContainerPg(state, { verbose = false } = {}) {
  const pg = state?.pg;
  if (!pg || pg.mode !== 'container') return false;
  const runtimePath =
    (pg.runtimePath && isExecutableFile(pg.runtimePath) && pg.runtimePath) ||
    findExecutable(pg.runtimeName || 'podman') ||
    findExecutable('docker');
  const name = pg.containerName || containerNameFor(state?.ports?.pg || 55432);
  if (!runtimePath || !name || !name.startsWith(CONTAINER_NAME_PREFIX)) return false;
  if (verbose) console.log(`Stopping PostgreSQL container ${name}...`);
  const stop = runCapture(runtimePath, ['stop', '-t', '10', name], { timeout: 30000 });
  const rm = runCapture(runtimePath, ['rm', '-f', name], { timeout: 30000 });
  const handled = (!stop.error && stop.status === 0) || (!rm.error && rm.status === 0);
  if (handled && verbose) console.log('Stopped PostgreSQL container.');
  return handled;
}

async function stopStack(state, { verbose = true, removeStateFile = true } = {}) {
  if (!state || typeof state !== 'object') {
    if (removeStateFile) removeStateQuiet();
    return false;
  }
  let stoppedSomething = false;
  const pids = state.pids || {};
  const appPath = state.paths?.appBin || appBin;
  const mockPath = state.paths?.mockBin || mockBin;

  if (pids.app) {
    const stopped = await terminatePid(pids.app, 'app', appPath, 'kudabox');
    if (stopped) {
      stoppedSomething = true;
      if (verbose) console.log(`Stopped Kudabox app (PID ${pids.app}).`);
    }
  }
  if (pids.mock1c) {
    const stopped = await terminatePid(pids.mock1c, 'mock-1c', mockPath, 'mock1c');
    if (stopped) {
      stoppedSomething = true;
      if (verbose) console.log(`Stopped mock-1C (PID ${pids.mock1c}).`);
    }
  }

  const pgMode = state.pg?.mode || state.mode;
  if (pgMode === 'system') {
    const pgCtl = pgCtlPathFromState(state);
    const dataDir = safeSystemPgDataDir(state);
    if (pgCtl) {
      const stopped = stopSystemPg(pgCtl, dataDir, { verbose });
      if (stopped) stoppedSomething = true;
    } else if (systemPgDataRunningWithoutCtl(dataDir)) {
      console.warn('Warning: pg_ctl was not found; system PostgreSQL may still be running.');
    }
  } else if (pgMode === 'container') {
    const stopped = stopContainerPg(state, { verbose });
    if (stopped) stoppedSomething = true;
  }

  if (removeStateFile) removeStateQuiet();
  return stoppedSomething;
}

function systemPgDataRunningWithoutCtl(dataDir) {
  try {
    return fs.existsSync(path.join(dataDir, 'postmaster.pid'));
  } catch {
    return false;
  }
}

function pgStateForPlan(pgPlan, config) {
  if (pgPlan.mode === 'system') {
    return {
      mode: 'system',
      dataDir: pgdataDir,
      socketDir: pgSocketDir,
      logFile: pgLog,
      binDir: pgPlan.binDir,
      tools: { ...pgPlan.tools },
      pgCtlPath: pgPlan.tools.pg_ctl,
    };
  }
  return {
    mode: 'container',
    runtimeName: pgPlan.runtimeName,
    runtimePath: pgPlan.runtimePath,
    image: pgPlan.image,
    containerName: containerNameFor(config.pgPort),
    dataDir: pgdataContainerDir,
    logFile: pgLog,
  };
}

function baseState(config, pgPlan) {
  return {
    version: 1,
    createdAt: new Date().toISOString(),
    updatedAt: new Date().toISOString(),
    mode: pgPlan.mode,
    host: config.host,
    connectHost: config.connectHost,
    repoRoot,
    runtimeDir,
    ports: {
      app: config.appPort,
      pg: config.pgPort,
      mock1c: config.mock1cPort,
    },
    pids: {
      app: null,
      mock1c: null,
    },
    paths: {
      binDir,
      appBin,
      mockBin,
      pgdata: pgdataDir,
      pgdataContainer: pgdataContainerDir,
      pgsocket: pgSocketDir,
      mock1c: mockDataDir,
      photos: photosDir,
      logsDir,
      runDir,
      stateFile,
      appLog,
      mockLog,
      pgLog,
    },
    pg: pgStateForPlan(pgPlan, config),
    urls: {
      app: formatUrl(config.host, config.appPort),
      mock1c: formatUrl(config.host, config.mock1cPort),
    },
  };
}

function pgOptionValue(value) {
  if (/^[A-Za-z0-9_./:@%+=,-]+$/.test(value)) {
    return value;
  }
  return `'${String(value).replace(/'/g, "'\\''")}'`;
}

async function waitForPgIsReady(pgIsReady, port, database, timeoutMs, logFile) {
  const deadline = Date.now() + timeoutMs;
  const args = ['-h', '127.0.0.1', '-p', String(port), '-U', DB_USER, '-d', database];
  let last = 'not ready';
  while (Date.now() < deadline) {
    const res = runCapture(pgIsReady, args, { timeout: 5000 });
    if (!res.error && res.status === 0) return;
    if (res.error) {
      last = res.error.message;
    } else {
      last = (res.stderr || res.stdout || `exit code ${res.status}`).trim();
    }
    await sleep(250);
  }
  throw new Error(
    `PostgreSQL did not become ready on 127.0.0.1:${port} within ${timeoutMs}ms (last: ${last}).${logFile ? logTailBlock(logFile) : ''}`,
  );
}

function ensureDatabase(tools, pgPort) {
  const queryArgs = [
    '-h',
    '127.0.0.1',
    '-p',
    String(pgPort),
    '-U',
    DB_USER,
    '-d',
    'postgres',
    '-tAc',
    `SELECT 1 FROM pg_database WHERE datname = '${DB_NAME}'`,
  ];
  const check = runCapture(tools.psql, queryArgs, { timeout: 30000 });
  if (check.error || check.status !== 0) {
    throw new Error(`Failed to query PostgreSQL databases.\n${formatCmdResult(tools.psql, queryArgs, check)}`);
  }
  if (check.stdout.trim() === '1') {
    return;
  }
  const createArgs = ['-h', '127.0.0.1', '-p', String(pgPort), '-U', DB_USER, DB_NAME];
  const create = runCapture(tools.createdb, createArgs, { timeout: 30000 });
  if (create.error || create.status !== 0) {
    throw new Error(`Failed to create database ${DB_NAME}.\n${formatCmdResult(tools.createdb, createArgs, create)}`);
  }
}

async function startSystemPg({ plan, config }) {
  fs.mkdirSync(pgdataDir, { recursive: true });
  fs.mkdirSync(pgSocketDir, { recursive: true });

  const versionFile = path.join(pgdataDir, 'PG_VERSION');
  if (!fs.existsSync(versionFile)) {
    const entries = fs.readdirSync(pgdataDir);
    if (entries.length > 0) {
      throw new Error(
        `PostgreSQL data directory ${pgdataDir} is not empty but has no PG_VERSION file. Remove the directory to let initdb recreate it.`,
      );
    }
    console.log('Initializing PostgreSQL data directory...');
    const initArgs = [
      `--username=${DB_USER}`,
      '--auth=trust',
      '--encoding=UTF8',
      '-D',
      pgdataDir,
    ];
    runChecked('initdb', plan.tools.initdb, initArgs, { timeout: 120000 });
  } else {
    if (systemPgRunning(plan.tools.pg_ctl, pgdataDir)) {
      stopSystemPg(plan.tools.pg_ctl, pgdataDir, { verbose: true });
    } else {
      const pidFile = path.join(pgdataDir, 'postmaster.pid');
      if (fs.existsSync(pidFile)) {
        const firstLine = fs.readFileSync(pidFile, 'utf8').split(/\r?\n/)[0].trim();
        const pid = Number(firstLine);
        if (!Number.isInteger(pid) || pid <= 1 || !isPidAlive(pid)) {
          try {
            fs.unlinkSync(pidFile);
          } catch {
            // Best effort cleanup of stale pid file.
          }
        }
      }
    }
  }

  console.log(`Starting PostgreSQL on 127.0.0.1:${config.pgPort}...`);
  const postgresOpts = `-p ${config.pgPort} -h 127.0.0.1 -k ${pgOptionValue(pgSocketDir)}`;
  const startArgs = [
    '-D',
    pgdataDir,
    '-l',
    pgLog,
    '-o',
    postgresOpts,
    '-w',
    '-t',
    '60',
    'start',
  ];
  const start = runCapture(plan.tools.pg_ctl, startArgs, { timeout: 90000 });
  if (start.error || start.status !== 0) {
    throw new Error(`Failed to start PostgreSQL.\n${formatCmdResult(plan.tools.pg_ctl, startArgs, start)}${logTailBlock(pgLog)}`);
  }

  await waitForPgIsReady(plan.tools.pg_isready, config.pgPort, 'postgres', 30000, pgLog);
  ensureDatabase(plan.tools, config.pgPort);
  await waitForPgIsReady(plan.tools.pg_isready, config.pgPort, DB_NAME, 30000, pgLog);
}

function containerLogs(runtimePath, name, tailCount = 60) {
  if (!runtimePath || !name) return '';
  const res = runCapture(runtimePath, ['logs', '--tail', String(tailCount), name], { timeout: 15000 });
  if (res.error) return '';
  return `${res.stdout || ''}${res.stderr || ''}`.trim();
}

async function waitForContainerPgReady(plan, config, name, timeoutMs) {
  const deadline = Date.now() + timeoutMs;
  let last = 'not ready';
  while (Date.now() < deadline) {
    const inspect = runCapture(plan.runtimePath, ['inspect', '-f', '{{.State.Running}}', name], {
      timeout: 10000,
    });
    if (inspect.error) {
      last = inspect.error.message;
    } else if (inspect.status !== 0) {
      last = (inspect.stderr || inspect.stdout || 'container inspect failed').trim();
    } else if (inspect.stdout.trim() !== 'true') {
      const logsOut = containerLogs(plan.runtimePath, name, 60);
      throw new Error(
        `PostgreSQL container ${name} exited before becoming ready.${logsOut ? `\n--- container logs ---\n${logsOut}` : ''}`,
      );
    } else {
      const ready = runCapture(
        plan.runtimePath,
        ['exec', name, 'pg_isready', '-U', DB_USER, '-d', DB_NAME],
        { timeout: 10000 },
      );
      if (!ready.error && ready.status === 0) {
        if (await canConnectTcp('127.0.0.1', config.pgPort, 1000)) {
          return;
        }
        last = `pg_isready succeeded but 127.0.0.1:${config.pgPort} is not accepting TCP connections`;
      } else if (ready.error) {
        last = ready.error.message;
      } else {
        last = (ready.stderr || ready.stdout || `pg_isready exit code ${ready.status}`).trim();
      }
    }
    await sleep(500);
  }
  const logsOut = containerLogs(plan.runtimePath, name, 60);
  throw new Error(
    `PostgreSQL container ${name} did not become ready within ${timeoutMs}ms (last: ${last}).${logsOut ? `\n--- container logs ---\n${logsOut}` : ''}`,
  );
}

async function startContainerPg({ plan, config }) {
  fs.mkdirSync(pgdataContainerDir, { recursive: true });
  const name = containerNameFor(config.pgPort);
  console.log(`Starting PostgreSQL container ${name} (${PG_IMAGE}) on 127.0.0.1:${config.pgPort}...`);
  const args = [
    'run',
    '-d',
    '--name',
    name,
    '--pull=never',
    '-p',
    `127.0.0.1:${config.pgPort}:5432`,
    '-e',
    `POSTGRES_DB=${DB_NAME}`,
    '-e',
    `POSTGRES_USER=${DB_USER}`,
    '-e',
    `POSTGRES_PASSWORD=${DB_PASSWORD}`,
    '-v',
    `${pgdataContainerDir}:/var/lib/postgresql/data`,
    plan.image,
  ];
  const res = runCapture(plan.runtimePath, args, { timeout: 120000 });
  if (res.error || res.status !== 0) {
    throw new Error(`Failed to start PostgreSQL container.\n${formatCmdResult(plan.runtimePath, args, res)}`);
  }
  await waitForContainerPgReady(plan, config, name, 90000);
}

function spawnDetached({ command, args = [], env, logFile }) {
  return new Promise((resolve, reject) => {
    fs.mkdirSync(path.dirname(logFile), { recursive: true });
    const fd = fs.openSync(logFile, 'a');
    let child;
    try {
      child = spawn(command, args, {
        cwd: repoRoot,
        env,
        detached: true,
        stdio: ['ignore', fd, fd],
      });
    } catch (err) {
      try {
        fs.closeSync(fd);
      } catch {
        // Ignore close errors.
      }
      reject(new Error(`Failed to start ${command}: ${err.message}`));
      return;
    }
    let settled = false;
    const closeFd = () => {
      try {
        fs.closeSync(fd);
      } catch {
        // Ignore close errors.
      }
    };
    child.once('error', (err) => {
      if (settled) return;
      settled = true;
      closeFd();
      reject(new Error(`Failed to start ${command}: ${err.message}`));
    });
    child.once('spawn', () => {
      if (settled) return;
      settled = true;
      closeFd();
      child.unref();
      resolve(child.pid);
    });
  });
}

function printReadySummary(state) {
  const urls = state.urls || {};
  console.log('');
  console.log('Kudabox offline stack is ready.');
  console.log(`App: ${urls.app}`);
  console.log(`Mock-1C: ${urls.mock1c}`);
  console.log(`PostgreSQL: 127.0.0.1:${state.ports.pg} (${state.mode}${state.pg?.containerName ? `, container ${state.pg.containerName}` : ''})`);
  console.log(`Logs: ${logsDir}`);
  console.log('Stop: npm run down');
  console.log('Smoke: DEMO_PASSWORD=<demo-password> npm run smoke');
}

async function up() {
  const config = loadConfig();
  const pgPlan = resolvePgPlan();

  // Build before stopping an existing stack so a build failure does not take it down.
  buildBinaries();

  if (fs.existsSync(stateFile)) {
    const existing = readState();
    if (existing) {
      console.log('Existing managed stack found; stopping it before restart...');
      await stopStack(existing, { verbose: true, removeStateFile: true });
    } else {
      console.warn(`Warning: ignoring unreadable state file ${stateFile}.`);
      removeStateQuiet();
    }
  }

  // Stop any leftover managed PostgreSQL that is not represented by a valid state file.
  if (pgPlan.mode === 'system') {
    if (systemPgRunning(pgPlan.tools.pg_ctl, pgdataDir)) {
      stopSystemPg(pgPlan.tools.pg_ctl, pgdataDir, { verbose: true });
    }
  } else {
    removeManagedContainer(pgPlan.runtimePath, containerNameFor(config.pgPort), { verbose: true });
  }

  await checkPortsAvailable(config);
  ensureRuntimeDirs();

  const state = baseState(config, pgPlan);
  writeState(state);

  try {
    if (pgPlan.mode === 'system') {
      await startSystemPg({ plan: pgPlan, config });
    } else {
      await startContainerPg({ plan: pgPlan, config });
    }

    const mockEnv = {
      ...process.env,
      MOCK1C_LISTEN_ADDR: formatAddress(config.host, config.mock1cPort),
      MOCK1C_DATA_DIR: mockDataDir,
    };
    console.log('Starting mock-1C...');
    const mockPid = await spawnDetached({
      command: mockBin,
      args: [],
      env: mockEnv,
      logFile: mockLog,
    });
    state.pids.mock1c = mockPid;
    writeState(state);
    await waitForHttp({
      label: 'mock-1C',
      url: `${state.urls.mock1c}/healthz`,
      timeoutMs: 30000,
      pid: mockPid,
      expectedPath: mockBin,
      expectedName: 'mock1c',
      logFile: mockLog,
    });

    const appEnv = {
      ...process.env,
      DATABASE_URL: `postgres://${DB_USER}:${DB_PASSWORD}@127.0.0.1:${config.pgPort}/${DB_NAME}?sslmode=disable`,
      LISTEN_ADDR: formatAddress(config.host, config.appPort),
      PHOTO_DIR: photosDir,
      INTEGRATION_MODE: 'mock',
      MOCK1C_URL: state.urls.mock1c,
      AI_MODE: 'off',
      OCR_MODE: 'off',
    };
    console.log('Starting Kudabox app...');
    const appPid = await spawnDetached({
      command: appBin,
      args: [],
      env: appEnv,
      logFile: appLog,
    });
    state.pids.app = appPid;
    writeState(state);
    await waitForHttp({
      label: 'Kudabox app',
      url: `${state.urls.app}/readyz`,
      timeoutMs: 120000,
      requireJsonOk: true,
      pid: appPid,
      expectedPath: appBin,
      expectedName: 'kudabox',
      logFile: appLog,
    });

    writeState(state);
    printReadySummary(state);
  } catch (err) {
    console.error('Deployment failed; stopping components started by this attempt...');
    try {
      await stopStack(state, { verbose: false, removeStateFile: true });
    } catch (cleanupErr) {
      console.error(`Cleanup warning: ${cleanupErr.message}`);
    }
    throw err;
  }
}

async function down() {
  if (!fs.existsSync(stateFile)) {
    console.log('Kudabox offline stack is not running (no state file). Data directories were left in place.');
    return;
  }
  const state = readState();
  if (!state) {
    console.warn(`Warning: ignoring unreadable state file ${stateFile}.`);
    removeStateQuiet();
    console.log('Kudabox offline stack is not running (invalid state file removed).');
    return;
  }
  const stopped = await stopStack(state, { verbose: true, removeStateFile: true });
  if (stopped) {
    console.log('Kudabox offline stack stopped. Data directories were left in place.');
  } else {
    console.log('Kudabox offline stack was already stopped. Data directories were left in place.');
  }
}

function systemPgStatus(state) {
  const dataDir = safeSystemPgDataDir(state);
  if (!fs.existsSync(path.join(dataDir, 'PG_VERSION'))) {
    return { running: false, ready: false };
  }
  const pgCtl = pgCtlPathFromState(state);
  if (!pgCtl) return { running: false, ready: false };
  const running = systemPgRunning(pgCtl, dataDir);
  if (!running) return { running: false, ready: false };
  let ready = false;
  const pgIsReady = pgIsReadyPathFromState(state);
  const port = state?.ports?.pg;
  if (pgIsReady && port) {
    const res = runCapture(
      pgIsReady,
      ['-h', '127.0.0.1', '-p', String(port), '-U', DB_USER, '-d', DB_NAME],
      { timeout: 10000 },
    );
    ready = !res.error && res.status === 0;
  } else {
    ready = true;
  }
  return { running, ready };
}

function containerPgStatus(state) {
  const pg = state?.pg;
  if (!pg || pg.mode !== 'container') return { running: false, ready: false };
  const runtimePath =
    (pg.runtimePath && isExecutableFile(pg.runtimePath) && pg.runtimePath) ||
    findExecutable(pg.runtimeName || 'podman') ||
    findExecutable('docker');
  const name = pg.containerName;
  if (!runtimePath || !name || !name.startsWith(CONTAINER_NAME_PREFIX)) {
    return { running: false, ready: false };
  }
  const inspect = runCapture(runtimePath, ['inspect', '-f', '{{.State.Running}}', name], {
    timeout: 15000,
  });
  const running = !inspect.error && inspect.status === 0 && inspect.stdout.trim() === 'true';
  if (!running) return { running: false, ready: false };
  const readyRes = runCapture(
    runtimePath,
    ['exec', name, 'pg_isready', '-U', DB_USER, '-d', DB_NAME],
    { timeout: 10000 },
  );
  return { running: true, ready: !readyRes.error && readyRes.status === 0 };
}

async function status() {
  const state = readState();
  if (!state) {
    console.log('Kudabox offline stack: stopped (no state file).');
    console.log('Start: npm run deploy');
    process.exitCode = 1;
    return;
  }

  const ports = state.ports || {};
  const host = state.host || '127.0.0.1';
  const appUrl = state.urls?.app || formatUrl(host, ports.app);
  const mockUrl = state.urls?.mock1c || formatUrl(host, ports.mock1c);
  const recordedAppBin = state.paths?.appBin || appBin;
  const recordedMockBin = state.paths?.mockBin || mockBin;
  const appPid = state.pids?.app;
  const mockPid = state.pids?.mock1c;

  const appProc = pidMatches(appPid, recordedAppBin, 'kudabox');
  const mockProc = pidMatches(mockPid, recordedMockBin, 'mock1c');
  const appReadyRes = await httpGet(`${appUrl}/readyz`, 2000);
  let appReady = false;
  if (appReadyRes.ok && appReadyRes.status === 200) {
    try {
      appReady = JSON.parse(appReadyRes.body).status === 'ok';
    } catch {
      appReady = false;
    }
  }
  const mockHealth = await httpGet(`${mockUrl}/healthz`, 1500);
  const mockHealthy = mockHealth.ok && mockHealth.status === 200;

  let pg;
  const pgMode = state.pg?.mode || state.mode;
  if (pgMode === 'container') {
    pg = containerPgStatus(state);
  } else {
    pg = systemPgStatus(state);
  }

  const overall = appProc && appReady ? 'running' : 'not ready';
  console.log(`Stack: ${overall}`);
  console.log(
    `App: ${appProc ? 'running' : 'stopped'} (PID ${appPid ?? '-'}) ${appUrl} readyz=${appReady ? 'ok' : 'unavailable'}`,
  );
  console.log(
    `Mock-1C: ${mockProc ? 'running' : 'stopped'} (PID ${mockPid ?? '-'}) ${mockUrl} healthz=${mockHealthy ? 'ok' : 'unavailable'}`,
  );
  if (pgMode === 'container') {
    console.log(
      `PostgreSQL: ${pg.running ? 'running' : 'stopped'} (container ${state.pg?.containerName || '-'}, 127.0.0.1:${ports.pg ?? '-'}, ready=${pg.ready ? 'yes' : 'no'})`,
    );
  } else {
    console.log(
      `PostgreSQL: ${pg.running ? 'running' : 'stopped'} (system, 127.0.0.1:${ports.pg ?? '-'}, data ${safeSystemPgDataDir(state)}, ready=${pg.ready ? 'yes' : 'no'})`,
    );
  }
  console.log(`Logs: ${state.paths?.logsDir || logsDir}`);
  console.log('Stop: npm run down');
  process.exitCode = appProc && appReady ? 0 : 1;
}

function logs() {
  const entries = [
    { label: 'app', file: appLog },
    { label: 'mock-1c', file: mockLog },
    { label: 'postgres', file: pgLog },
  ];
  for (const entry of entries) {
    console.log(`=== ${entry.label} (${entry.file}) ===`);
    if (!fs.existsSync(entry.file)) {
      console.log('(no log file yet)');
      continue;
    }
    const tail = tailLines(entry.file, 80);
    console.log(tail || '(log file is empty)');
  }

  const state = readState();
  if (state?.pg?.mode === 'container') {
    const pg = state.pg;
    const runtimePath =
      (pg.runtimePath && isExecutableFile(pg.runtimePath) && pg.runtimePath) ||
      findExecutable(pg.runtimeName || 'podman') ||
      findExecutable('docker');
    const name = pg.containerName;
    if (runtimePath && name && name.startsWith(CONTAINER_NAME_PREFIX)) {
      const out = containerLogs(runtimePath, name, 80);
      if (out) {
        console.log(`=== postgres container ${name} ===`);
        console.log(out);
      }
    }
  }
}

function smoke() {
  const state = readState();
  if (!state) {
    console.error('ERROR: Kudabox offline stack state was not found. Start the stack first: npm run deploy');
    process.exitCode = 1;
    return;
  }
  if (!process.env.DEMO_PASSWORD || !process.env.DEMO_PASSWORD.trim()) {
    console.error('ERROR: DEMO_PASSWORD is required for the smoke check.');
    console.error('Run: DEMO_PASSWORD=<demo-password> npm run smoke');
    process.exitCode = 1;
    return;
  }
  const ports = state.ports || {};
  if (!ports.app || !ports.mock1c) {
    console.error(`ERROR: state file ${stateFile} has no app/mock-1C ports. Restart the stack with: npm run deploy`);
    process.exitCode = 1;
    return;
  }
  const host = state.host || '127.0.0.1';
  const appUrl = state.urls?.app || formatUrl(host, ports.app);
  const mockUrl = state.urls?.mock1c || formatUrl(host, ports.mock1c);
  const smokeScript = path.join(repoRoot, 'scripts', 'smoke.sh');
  if (!fs.existsSync(smokeScript)) {
    console.error(`ERROR: smoke script not found at ${smokeScript}`);
    process.exitCode = 1;
    return;
  }
  const extraArgs = process.argv.slice(3);
  const res = spawnSync('bash', [smokeScript, ...extraArgs], {
    cwd: repoRoot,
    stdio: 'inherit',
    env: {
      ...process.env,
      BASE_URL: appUrl,
      MOCK1C_URL: mockUrl,
    },
  });
  if (res.error) {
    console.error(`ERROR: failed to run scripts/smoke.sh: ${res.error.message}`);
    process.exitCode = 1;
    return;
  }
  if (res.signal) {
    console.error(`ERROR: scripts/smoke.sh terminated by signal ${res.signal}`);
    process.exitCode = 1;
    return;
  }
  process.exitCode = typeof res.status === 'number' ? res.status : 1;
}

async function main() {
  const command = process.argv[2] || 'up';
  switch (command) {
    case 'up':
      await up();
      break;
    case 'down':
      await down();
      break;
    case 'status':
      await status();
      break;
    case 'logs':
      logs();
      break;
    case 'smoke':
      smoke();
      break;
    case 'help':
    case '--help':
    case '-h':
      printUsage();
      break;
    default:
      console.error(`ERROR: unknown command ${JSON.stringify(command)}`);
      printUsage();
      process.exitCode = 2;
      break;
  }
}

main().catch((err) => {
  console.error(`ERROR: ${err?.message || err}`);
  process.exitCode = 1;
});
