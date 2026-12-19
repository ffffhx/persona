import { assistantSearchPaths } from './compat.js'
// Persistent stdio JSON-RPC client for `agy acp`.
import { spawn } from 'node:child_process'
import { EventEmitter } from 'node:events'
import { createInterface } from 'node:readline'
import { mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { homedir, tmpdir } from 'node:os'
import { delimiter, join } from 'node:path'
import { randomUUID } from 'node:crypto'
import { request } from 'node:http'

export class AgyAcpClient extends EventEmitter {
  constructor(options = {}) {
    super()
    this.bin = options.bin || 'agy'
    this.profileDir = options.profileDir
    this.checkProfile = options.checkProfile
    this.recordQuotaOwner = options.recordQuotaOwner ?? Boolean(options.checkProfile)
    this.profileLabel = options.profileLabel || 'Pro'
    this.env = options.env
    this.args = options.args || ['acp']
    this.log = options.log || (() => {})
    this.onPermissionRequest = options.onPermissionRequest || null
    this.proc = null
    this.procPid = null
    this.readyPromise = null
    this.nextId = 1
    this.pending = new Map()
    this.loadedSessions = new Map() // sessionId -> boolean (hasMcp)
    this.loadingSessions = new Map() // sessionId -> { child, hasMcp, promise }
    this.availableModels = null
    this.agentVersion = ''
    // Counts the agy processes started: a model list read from one carries its generation (#10368).
    this.generation = 0
    this.closed = false
    this.initTimeoutMs = options.initTimeoutMs ?? 60_000
    this.loadTimeoutMs = options.loadTimeoutMs ?? 120_000
    // How long a stopped agy gets to exit on SIGTERM before it is killed.
    this.killGraceMs = options.killGraceMs ?? 3_000
    // Kills in flight: each resolves once its agy is gone. stop() waits for all of them, so an agy dropped earlier (a
    // failed initialize, a stdin error) that ignores SIGTERM cannot outlive the companion.
    this.dying = new Set()
    this.nativeLogs = new Map()
  }

  async ensureStarted() {
    if (this.closed) throw stoppedError()
    if (this.readyPromise && (this.proc || this.profileDir)) return this.readyPromise
    this.readyPromise = this.profileDir && this.dying.size ? Promise.all([...this.dying]).then(() => {
      if (this.closed) throw stoppedError()
      return this._start()
    }) : this._start()
    const starting = this.readyPromise
    if (this.profileDir) starting.catch(() => {
      if (this.readyPromise === starting) this.readyPromise = null
    })
    return starting
  }

  async _start() {
    const identity = this.profileDir && (this.checkProfile?.() || statSync(this.profileDir, { bigint: true }))
    const home = homedir()
    const extraPath = assistantSearchPaths(home).join(delimiter)
    const directory = mkdtempSync(join(tmpdir(), 'persona-agy-'))
    const nativeLog = join(directory, 'native.log')
    writeFileSync(nativeLog, '', { mode: 0o600 })
    this.generation += 1
    let bin = this.bin
    let args = [...this.args, '--log-file', nativeLog]
    if (this.profileDir) {
      // Hold the flock in a small wrapper with O_CLOEXEC instead of inheriting it across exec:
      // agy's MCP servers and background tools (e.g. bytedcli, op daemon) must never inherit
      // .persona-agy.lock, or an orphaned child would wedge profile ownership across restarts.
      // The wrapper still outlives a killed companion until agy itself exits, and runs in its own
      // process group so _kill's SIGKILL escalation terminates both wrapper and agy together.
      this.ownerToken = randomUUID()
      args = ['-c', ownerExec, this.profileDir, String(identity.dev), String(identity.ino), this.recordQuotaOwner ? this.ownerToken : '', bin, ...args, '--process-per-session=false']
      bin = 'python3'
    }
    const childEnv = { ...process.env, PATH: `${extraPath}${delimiter}${process.env.PATH || ''}`, ...this.env }
    childEnv.AGY_CLI_DISABLE_AUTO_UPDATE ??= 'true'
    const child = spawn(bin, args, {
      windowsHide: true,
      stdio: this.profileDir ? ['pipe', 'pipe', 'pipe', 'pipe'] : ['pipe', 'pipe', 'pipe'],
      detached: Boolean(this.profileDir),
      env: childEnv,
    })
    this.proc = child
    this.procPid = this.profileDir ? null : child.pid
    const innerPidReady = this.profileDir ? new Promise((resolve) => {
      let buf = ''
      const pipe = child.stdio[3]
      if (!pipe) return resolve(null)
      pipe.on('data', (chunk) => { buf += String(chunk) })
      pipe.once('error', () => resolve(null))
      pipe.once('end', () => {
        const parsed = Number(buf.trim())
        resolve(Number.isInteger(parsed) && parsed > 0 ? parsed : null)
      })
    }) : Promise.resolve(child.pid)
    this.nativeLogs.set(child, { directory, file: nativeLog })
    this.loadedSessions.clear()
    this.loadingSessions.clear()
    // A missing binary ('exit' never comes then) or a failed kill: without a listener the companion would crash.
    child.on('error', (err) => {
      this.log(`agy acp process error: ${err.message}`)
      this._forget(child, err)
      if (!child.pid) this._removeNativeLog(child)
    })

    const rl = createInterface({ input: child.stdout, crlfDelay: Infinity })
    rl.on('line', (line) => {
      const trimmed = line.trim()
      if (!trimmed) return
      let msg
      try {
        msg = JSON.parse(trimmed)
      } catch {
        return
      }
      this._onMessage(msg, child)
    })

    if (this.profileDir) child.stdout.once('end', () => {
      // A half-closed ACP pipe can leave the process and its jobs alive.
      setImmediate(() => {
        if (this._forget(child, unconfirmedOwner(`${this.profileLabel} ACP 输出已关闭，请核对 profile 所有权`))) void this._kill(child)
      })
    })
    child.stderr.on('data', (chunk) => {
      const s = String(chunk).trim()
      if (s) this.log(`agy acp stderr: ${s}`)
    })

    // EPIPE: agy closed its stdin or exited before 'exit' arrived. It cannot take requests any more.
    child.stdin.on('error', (err) => {
      this.log(`agy acp stdin error: ${err.message}`)
      if (this._forget(child, err)) void this._kill(child)
    })
    child.on('exit', (code, sig) => {
      this.log(`agy acp exited (code=${code}, sig=${sig})`)
      this._forget(child, this.profileDir && code === 73 ? unconfirmedOwner(`${this.profileLabel} profile 已由另一 companion 占用`)
        : new Error(`agy acp exited (${code ?? sig})`))
      this._removeNativeLog(child)
    })

    let init
    try {
      init = await this._rawCall('initialize', {
        protocolVersion: 1,
        clientCapabilities: {},
        clientInfo: { name: 'persona', version: '0.1.0' },
      }, this.initTimeoutMs)
    } catch (err) {
      // An agy that did not initialize is of no use: end it, and let the next call start a fresh one. (Already
      // forgotten: it exited, failed to spawn, or stop() or a stdin error ended it.)
      if (this._forget(child, err)) void this._kill(child)
      throw err
    }
    const innerPid = await innerPidReady
    if (this.proc === child && this.profileDir) this.procPid = innerPid || child.pid
    this.canLoad = Boolean(init?.agentCapabilities?.loadSession)
    this.agentVersion = init?.agentInfo?.version || ''
    if (this.profileDir && this.proc === child) this.emit('ready', this.pid)
    return init
  }

  /** Actual agy PID: for profile-locked clients this is the inner agy process, not the lock wrapper. */
  get pid() {
    if (!this.proc) return null
    return this.profileDir ? this.procPid : this.proc.pid
  }

  /**
   * Drop `child` when it is still the current process: later calls start a new one and every pending call fails with
   * `err`. A process that is not the current one any more (replaced, stopped) changes nothing. True when it was dropped.
   */
  _forget(child, err) {
    if (this.proc !== child) return false
    const loaded = [...this.loadedSessions.keys()]
    this.proc = null
    this.procPid = null
    this.readyPromise = null
    this.loadedSessions.clear()
    this.loadingSessions.clear()
    if (this.profileDir) this.emit('disconnect', loaded)
    this.availableModels = null
    this.agentVersion = ''
    const pending = [...this.pending.values()]
    this.pending.clear()
    for (const p of pending) p.reject(err)
    return true
  }

  /** End `child`: close its stdin, SIGTERM, and SIGKILL when it is still there after the grace period. */
  _kill(child) {
    try {
      child.stdin?.end()
    } catch {}
    // No pid: the spawn failed, there is nothing to signal.
    if (!child.pid || child.exitCode !== null || child.signalCode !== null) return Promise.resolve()
    const gone = new Promise((resolve) => {
      let hardTimer
      const timer = setTimeout(() => {
        if (child.exitCode !== null || child.signalCode !== null) return
        this.log(`agy acp did not exit ${this.killGraceMs}ms after SIGTERM, killing it`)
        if (this.profileDir) {
          // Ask the lock wrapper to SIGKILL agy and reap it before releasing .persona-agy.lock.
          try {
            child.kill('SIGUSR1')
          } catch {}
          hardTimer = setTimeout(() => {
            if (child.exitCode !== null || child.signalCode !== null) return
            try {
              process.kill(-child.pid, 'SIGKILL')
            } catch {}
            try {
              child.kill('SIGKILL')
            } catch {}
          }, 1_000)
          hardTimer.unref?.()
          return
        }
        try {
          child.kill('SIGKILL')
        } catch {}
      }, this.killGraceMs)
      timer.unref?.()
      child.once('exit', () => {
        clearTimeout(timer)
        clearTimeout(hardTimer)
        resolve()
      })
      try {
        child.kill('SIGTERM')
      } catch {}
    })
    this.dying.add(gone)
    void gone.then(() => this.dying.delete(gone))
    return gone
  }

  _send(obj) {
    if (this.closed) throw stoppedError()
    if (!this.proc || !this.proc.stdin.writable) {
      throw new Error('agy acp process is not writable')
    }
    this.proc.stdin.write(`${JSON.stringify(obj)}\n`)
  }

  /**
   * Answer a request `child` made. Never throws: when that process is gone (it exited while the phone decided), the
   * answer has nobody to go to and is dropped.
   */
  _reply(child, obj) {
    try {
      if (child && child === this.proc && child.stdin.writable) {
        child.stdin.write(`${JSON.stringify(obj)}\n`)
        return
      }
      this.log(`agy acp: dropped the answer to request ${obj.id}, the agy process that asked is gone`)
    } catch (err) {
      this.log(`agy acp: could not answer request ${obj.id}: ${err?.message || err}`)
    }
  }

  _rawCall(method, params, timeoutMs = 60_000) {
    const id = this.nextId++
    return new Promise((resolve, reject) => {
      const timer = timeoutMs > 0 ? setTimeout(() => {
        this.pending.delete(id)
        reject(new Error(`agy acp ${method} timed out after ${timeoutMs}ms`))
      }, timeoutMs) : null
      this.pending.set(id, {
        resolve: (res) => { clearTimeout(timer); resolve(res) },
        reject: (err) => { clearTimeout(timer); reject(err) },
      })
      try {
        this._send({ jsonrpc: '2.0', id, method, params })
      } catch (err) {
        clearTimeout(timer)
        this.pending.delete(id)
        reject(err)
      }
    })
  }

  /** Send a JSON-RPC notification (no id, no answer). False when no agy process is running to take it. */
  notify(method, params) {
    if (!this.proc || !this.proc.stdin.writable) return false
    try {
      this._send({ jsonrpc: '2.0', method, params })
      return true
    } catch (err) {
      this.log(`agy acp: could not send ${method}: ${err.message}`)
      return false
    }
  }

  async call(method, params, timeoutMs = 60_000) {
    await this.ensureStarted()
    return this._rawCall(method, params, timeoutMs)
  }

  _onMessage(msg, child) {
    if (this.profileDir && child !== this.proc) return
    if (msg.id !== undefined && (msg.result !== undefined || msg.error !== undefined)) {
      const entry = this.pending.get(msg.id)
      if (!entry) return
      this.pending.delete(msg.id)
      if (msg.error) {
        const err = new Error(msg.error.message || `ACP error ${msg.error.code}`)
        err.code = msg.error.code
        if (msg.error.data !== undefined) err.data = msg.error.data
        entry.reject(err)
      } else {
        entry.resolve(msg.result)
      }
      return
    }

    if (msg.id !== undefined && msg.method) {
      void this._onServerRequest(msg.id, msg.method, msg.params, child)
      return
    }

    if (msg.method === 'session/update' && msg.params) {
      this.emit('update', msg.params)
    }
  }

  /** Answer a request from the agy process `child`. Never throws: the reply may find that process gone. */
  async _onServerRequest(id, method, params, child) {
    if (child !== this.proc) {
      // It came from a process already dropped (exited, stopped): nobody is left to answer, so don't ask the phone.
      this._reply(child, { jsonrpc: '2.0', id, error: { code: -32000, message: 'agy acp process is gone' } })
      return
    }
    try {
      if (method === 'session/request_permission' && this.onPermissionRequest) {
        const result = await this.onPermissionRequest(params)
        this._reply(child, { jsonrpc: '2.0', id, result })
        return
      }
      // Default fallback for unhandled permission requests: select allow_once if available
      if (method === 'session/request_permission') {
        const opts = Array.isArray(params?.options) ? params.options : []
        const allow = opts.find((o) => o.kind === 'allow_once' || o.kind === 'allow_always') || opts[0]
        this._reply(child, {
          jsonrpc: '2.0',
          id,
          result: allow ? { outcome: { outcome: 'selected', optionId: allow.optionId } } : { outcome: { outcome: 'cancelled' } },
        })
        return
      }
      this._reply(child, { jsonrpc: '2.0', id, error: { code: -32601, message: `Method not found: ${method}` } })
    } catch (err) {
      this._reply(child, { jsonrpc: '2.0', id, error: { code: -32000, message: err?.message || 'Internal error' } })
    }
  }

  async listSessions() {
    const res = await this.call('session/list', {}, 20_000)
    return Array.isArray(res?.sessions) ? res.sessions : []
  }

  _removeNativeLog(child) {
    const log = this.nativeLogs.get(child)
    this.nativeLogs.delete(child)
    try { if (log) rmSync(log.directory, { recursive: true, force: true }) } catch (error) { this.log(`agy acp log cleanup: ${error.message}`) }
  }

  /** The native service belongs to this ACP process. Its port comes only from that process's private log. */
  async nativeRequest(method, params, beforeSend) {
    await this.ensureStarted()
    const child = this.proc
    const file = this.nativeLogs.get(child)?.file
    const portOf = () => file && Number(/random port at (\d+) for HTTP(?:\r?\n|$)/m.exec(readFileSync(file, 'utf8'))?.[1])
    // Initialize alone leaves the native service unopened. Listing sessions opens it without resuming one.
    if (!portOf()) {
      const state = this.nativeLogs.get(child)
      state.ready ??= this._rawCall('session/list', {}, 20_000).catch((error) => {
        delete state.ready
        throw error
      })
      await state.ready
    }
    if (child !== this.proc) throw new Error('Antigravity process changed during the conversation operation')
    const port = portOf()
    if (!port || port > 65535) throw new Error('Antigravity did not expose its native conversation service')
    beforeSend?.()
    const body = JSON.stringify(params)
    return new Promise((resolve, reject) => {
      const req = request({ hostname: '127.0.0.1', port,
        path: `/exa.language_server_pb.LanguageServerService/${method}`, method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Connect-Protocol-Version': '1', 'Content-Length': Buffer.byteLength(body) },
      }, (res) => {
        const chunks = []
        res.on('data', (chunk) => chunks.push(chunk))
        res.on('error', reject)
        res.on('end', () => {
          if (child !== this.proc) return reject(new Error('Antigravity process changed during the conversation operation'))
          let value
          try { value = JSON.parse(Buffer.concat(chunks).toString('utf8')) } catch (error) {
            if (res.statusCode === 200) return reject(error)
          }
          if (res.statusCode !== 200) return reject(Object.assign(
            new Error(value?.message || `Antigravity conversation service returned ${res.statusCode}`), { status: res.statusCode }))
          resolve(value)
        })
      })
      req.setTimeout(15_000, () => req.destroy(new Error('Antigravity conversation operation timed out')))
      req.on('error', reject)
      req.end(body)
    })
  }

  async newSession({ cwd, mcpServers = [] }) {
    const res = await this.call('session/new', { cwd, mcpServers }, 30_000)
    if (res?.sessionId) {
      this.loadedSessions.set(res.sessionId, mcpServers.length > 0)
      if (res.models?.availableModels) this.availableModels = res.models.availableModels
    }
    return res
  }

  isLoadingSession(sessionId) {
    return this.loadingSessions.has(sessionId)
  }

  async ensureSessionLoaded(sessionId, cwd, mcpServers = []) {
    const wantMcp = mcpServers.length > 0
    while (true) {
      await this.ensureStarted()
      if (this.loadedSessions.has(sessionId) && (!wantMcp || this.loadedSessions.get(sessionId))) {
        return
      }
      const child = this.proc
      const inflight = this.loadingSessions.get(sessionId)
      if (inflight && inflight.child === child) {
        if (!wantMcp || inflight.hasMcp) return inflight.promise
        await inflight.promise.catch(() => {})
        continue
      }
      const params = { sessionId, cwd: cwd || process.env.HOME || '/tmp', mcpServers }
      const promise = (async () => {
        try {
          const method = this.profileDir && this.canLoad ? 'session/load' : 'session/resume'
          const res = await this._rawCall(method, params, this.loadTimeoutMs)
          if (this.profileDir && child !== this.proc) throw new Error(`${this.profileLabel} ACP changed while loading the session`)
          this.loadedSessions.set(sessionId, wantMcp)
          if (res?.models?.availableModels) this.availableModels = res.models.availableModels
          return res
        } finally {
          if (this.loadingSessions.get(sessionId)?.promise === promise) {
            this.loadingSessions.delete(sessionId)
          }
        }
      })()
      this.loadingSessions.set(sessionId, { child, hasMcp: wantMcp, promise })
      return promise
    }
  }

  async setModel(sessionId, modelId, timeoutMs = 15_000) {
    if (!modelId) return
    return this.call('session/set_model', { sessionId, modelId }, timeoutMs)
  }

  async setMode(sessionId, modeId) {
    if (!modeId) return
    return this.call('session/set_mode', { sessionId, modeId }, 15_000)
  }

  async setConfigOption(sessionId, configId, value) {
    if (!configId || value === undefined || value === '') return
    return this.call('session/set_config_option', { sessionId, configId, value }, 15_000)
  }

  // The caller journaled a possible dispatch to this exact process. Never start
  // another child or silently move a prompt to another generation here.
  promptLoaded(sessionId, prompt, generation) {
    if (!this.proc || this.generation !== generation || !this.loadedSessions.has(sessionId)) {
      throw new Error('Pro ACP changed before prompt dispatch')
    }
    return this._rawCall('session/prompt', { sessionId, prompt }, 0)
  }

  async prompt(sessionId, promptBlocks) {
    // Turn execution can take minutes
    return this.call('session/prompt', { sessionId, prompt: promptBlocks }, 0)
  }

  // ACP's session/cancel is a notification: the agent ends the running session/prompt with stopReason 'cancelled' and
  // answers nothing else (sent as a request, an agent that follows the spec rejects it and keeps running). With no agy
  // process there is no turn to cancel.
  async cancel(sessionId) {
    this.notify('session/cancel', { sessionId })
  }

  async closeSession(sessionId) {
    this.loadedSessions.delete(sessionId)
    try {
      return await this.call('session/close', { sessionId }, 10_000)
    } catch {
      return {}
    }
  }

  /**
   * Replace the running agy: it is dropped as an agy that exited is, so the next call starts a fresh one, and ended.
   * Calls still pending on it fail with `reason`. Resolves once it is gone. The caller makes sure no turn is running.
   */
  recycle(reason = 'agy acp recycled') {
    const child = this.proc
    if (!child || !this._forget(child, new Error(reason))) return Promise.resolve()
    this.log(`agy acp: replacing the process (${reason})`)
    return this._kill(child)
  }

  /**
   * Stop for good: pending and later calls fail at once and agy is never started again. agy gets its stdin closed and
   * SIGTERM, and SIGKILL when it is still running after the grace period. Resolves once it is gone, and so is every agy
   * dropped earlier that was still inside its grace period.
   */
  stop() {
    this.closed = true
    const child = this.proc
    if (child) {
      this._forget(child, stoppedError())
      void this._kill(child)
    }
    return Promise.all([...this.dying]).then(() => {})
  }
}

const ownerExec = `
import fcntl, os, signal, sqlite3, subprocess, sys
os.set_inheritable(3, False)
directory = os.open(sys.argv[1], os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
st = os.fstat(directory)
if (st.st_dev, st.st_ino) != (int(sys.argv[2]), int(sys.argv[3])): sys.exit(73)
lock = os.open('.persona-agy.lock', os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600, dir_fd=directory)
os.set_inheritable(lock, False)
try:
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
except BlockingIOError:
    sys.exit(73)
proc = None
pending_signal = None
def forward(signum, _frame):
    global pending_signal
    target = signal.SIGKILL if signum == signal.SIGUSR1 else signum
    if proc is not None:
        if proc.poll() is None:
            try:
                proc.send_signal(target)
            except ProcessLookupError:
                pass
    else:
        pending_signal = target
for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP, signal.SIGUSR1):
    signal.signal(sig, forward)
if pending_signal is not None:
    os.close(directory)
    os.close(lock)
    os.close(3)
    sig = pending_signal
    if sig != signal.SIGKILL:
        signal.signal(sig, signal.SIG_DFL)
    os.kill(os.getpid(), sig)
try:
    proc = subprocess.Popen(sys.argv[5:], close_fds=True)
except OSError as err:
    os.close(directory)
    os.close(lock)
    os.close(3)
    sys.stderr.write(f'{err}\\n')
    sys.stderr.flush()
    sys.exit(127 if isinstance(err, FileNotFoundError) else 126)
# Serialize the ownership change with snapshot publication before reporting the PID to the companion.
if sys.argv[4]:
    cwd = os.open('.', os.O_RDONLY)
    os.fchdir(directory)
    db = sqlite3.connect('.persona-pro-sessions.sqlite')
    with db:
        db.execute('BEGIN IMMEDIATE')
        fcntl.flock(directory, fcntl.LOCK_EX)
        db.execute('INSERT OR REPLACE INTO quota_owner VALUES (1,?,?)', (sys.argv[4], proc.pid))
    db.close()
    os.fchdir(cwd)
    os.close(cwd)
os.close(directory)
try:
    os.write(3, f'{proc.pid}\\n'.encode())
except OSError:
    pass
os.close(3)
devnull = os.open(os.devnull, os.O_RDWR)
for fd in (0, 1, 2):
    os.dup2(devnull, fd)
if devnull > 2:
    os.close(devnull)
if pending_signal is not None and proc.poll() is None:
    sig = pending_signal
    pending_signal = None
    try:
        proc.send_signal(sig)
    except ProcessLookupError:
        pass
while True:
    try:
        rc = proc.wait()
        break
    except InterruptedError:
        continue
os.close(lock)
if rc < 0:
    sig = -rc
    if sig != signal.SIGKILL:
        signal.signal(sig, signal.SIG_DFL)
    os.kill(os.getpid(), sig)
sys.exit(rc)
`

function unconfirmedOwner(message) {
  return Object.assign(new Error(message), { code: 'AGY_OWNER_UNCONFIRMED' })
}

function stoppedError() {
  return new Error('agy acp client stopped')
}
