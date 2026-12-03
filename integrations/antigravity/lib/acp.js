import { isAuthenticationRequired, nativeAuthError } from "./errors.js";
import { NativeOAuthRecovery, isNativeOAuthChannel } from "./pool.js";
import { fileSignInEnv } from "./sign-in.js";
import{RpcError}from"../../runtime-sdk/index.js";
import{assistantSearchPaths}from"./compat.js";import{nativeMethodMissing,nativePortOf}from"./probe.js";import{spawn}from"node:child_process";import{EventEmitter}from"node:events";import{createInterface}from"node:readline";import{existsSync,lstatSync,mkdirSync,mkdtempSync,readFileSync,realpathSync,rmSync,statSync,writeFileSync}from"node:fs";import{tmpdir}from"node:os";import{join,dirname,delimiter,isAbsolute,sep}from"node:path";import{request}from"node:http";const launchPath=(value,cwd)=>value.split(delimiter).map(entry=>isAbsolute(entry)?entry:cwd+sep+entry).join(delimiter),sessionPath=(value,cwd)=>value&&!isAbsolute(value)?cwd+sep+value:value,INBOX_ATTESTED_METHODS=new Set(["session/resume","session/load","session/prompt","session/set_model","session/set_mode","session/set_config_option"]),abortError=signal=>signal?.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"}),awaitSignal=(promise,signal)=>{if(!signal)return promise;if(signal.aborted)return Promise.reject(abortError(signal));let onAbort;const aborted=new Promise((_,reject)=>{onAbort=()=>reject(abortError(signal));signal.addEventListener("abort",onAbort,{once:!0})});return Promise.race([promise,aborted]).finally(()=>signal.removeEventListener("abort",onAbort))};class AgyAcpClient extends EventEmitter{constructor(options={}){super(),this.beforeStart=options.beforeStart,this.onStartError=options.onStartError,this.startAbort=new AbortController,this.startFlight=null,this.startFlightState=null,this.startFlights=new Set,this.bin=options.bin||"agy",/[/\\]/.test(this.bin)&&!isAbsolute(this.bin)&&(this.bin=process.cwd()+sep+this.bin),this.proxy=options.proxy,this.env={...options.env||{}},this.unsetEnv=Array.isArray(options.unsetEnv)?[...options.unsetEnv]:[],this.authMethod=options.authMethod||"",this.channelSpec=options.channelSpec,this.authRecovery=options.authRecovery||new NativeOAuthRecovery,this.authMethods=[],this.promptAttempts=new Set,this.args=options.args||["acp"],this.log=options.log||(()=>{}),this.onPermissionRequest=options.onPermissionRequest||null,this.onElicitationRequest=options.onElicitationRequest||null,this.inbox=options.inbox===!0,this.guest=options.guest===!0,this.attestedProc=null,this.attestedPid=0,this.proc=null,this.readyPromise=null,this.nextId=1,this.pending=new Map,this.late=new Map,this.permissionRequests=0,this.loadedSessions=new Map,this.availableModels=null,this.agentVersion="",this.supportsAdditionalDirectories=!1,this.closed=!1,this.initTimeoutMs=options.initTimeoutMs??6e4,this.promptInactivityMs=options.promptInactivityMs??promptInactivityFromEnv(),this.hasLiveBackground=options.hasLiveBackground||null,this.killGraceMs=options.killGraceMs??3e3,this.dying=new Set,this.nativeLogs=new Map,this.launchCwd=process.cwd()}async ensureStarted(timeoutMs = 0, callerSignalOrOpts = null) {
  const signal=callerSignalOrOpts&&typeof callerSignalOrOpts==="object"&&"aborted"in callerSignalOrOpts?callerSignalOrOpts:callerSignalOrOpts?.signal??null;
  if(signal?.aborted)throw abortError(signal);
  if(this.proxy&&!this.closed)await this.proxy.check();
  if(signal?.aborted)throw abortError(signal);
  if(this.closed)throw stoppedError();
  const makeTimeoutError=()=>{
    const stage=this.startStage;
    const msg=`agy acp startup timed out after ${timeoutMs}ms`;
    if(stage==="pool_admission")return Object.assign(new RpcError(msg,"agy_pool_full",{delivered:"none",retryable:true}),{acpTimeout:true});
    if(stage==="cold_start")return Object.assign(new RpcError(msg,"agy_cold_start_timeout",{delivered:"none",retryable:true}),{acpTimeout:true});
    return Object.assign(new Error(msg),{acpTimeout:true});
  };
  const waitExisting=promise=>{
    if(!(timeoutMs>0)&&!signal)return promise;
    let timer,onAbort;
    const cancel=new Promise((_,reject)=>{
      if(signal){
        onAbort=()=>reject(abortError(signal));
        if(signal.aborted)return onAbort();
        signal.addEventListener("abort",onAbort,{once:true});
      }
      if(timeoutMs>0){
        timer=setTimeout(()=>reject(makeTimeoutError()),timeoutMs);
        timer.unref?.();
      }
    });
    return Promise.race([promise,cancel]).finally(()=>{clearTimeout(timer);if(onAbort)signal?.removeEventListener("abort",onAbort);});
  };
  const joinFlight=(state,existingCaller)=>{
    const caller=existingCaller||{};
    if(!existingCaller)state.callers.add(caller);
    let left=false,timer,onAbort,rejectWait;
    const leave=reason=>{
      if(left)return;
      left=true;
      clearTimeout(timer);
      if(onAbort)signal?.removeEventListener("abort",onAbort);
      state.callers.delete(caller);
      if(reason&&state.callers.size===0&&!state.startupAbort.signal.aborted){
        if(this.startFlightState===state)this.startFlightState=null;
        state.startupAbort.abort(reason);
      }
    };
    const waitPromise=new Promise((_,reject)=>{rejectWait=reject;});
    if(signal){
      onAbort=()=>{
        const err=abortError(signal);
        leave(err);
        rejectWait(err);
      };
      if(signal.aborted){onAbort();return waitPromise;}
      signal.addEventListener("abort",onAbort,{once:true});
    }
    if(timeoutMs>0){
      timer=setTimeout(()=>{
        const err=makeTimeoutError();
        leave(err);
        rejectWait(err);
      },timeoutMs);
      timer.unref?.();
    }
    return Promise.race([state.flight,waitPromise]).finally(()=>leave());
  };
  if(this.startFlightState&&!this.startFlightState.startupAbort.signal.aborted)return joinFlight(this.startFlightState);
  if(this.proc&&this.readyPromise&&this.startFlights.size===0)return waitExisting(this.readyPromise);
  const prevFlights=[...this.startFlights];
  const startupAbort=new AbortController;
  const stopped=()=>startupAbort.abort(this.startAbort.signal.reason);
  if(this.startAbort.signal.aborted)stopped();
  else this.startAbort.signal.addEventListener("abort",stopped,{once:true});
  const caller={};
  const state={startupAbort,callers:new Set([caller]),flight:null};
  const flight=(async()=>{
    try {
      if(prevFlights.length)await awaitSignal(Promise.all(prevFlights.map(p=>p.catch(()=>{}))),startupAbort.signal);
      if(this.closed)throw stoppedError();
      if(startupAbort.signal.aborted)throw abortError(startupAbort.signal);
      if(this.proc&&this.readyPromise)return await awaitSignal(this.readyPromise,startupAbort.signal);
      if(this.beforeStart)await this.beforeStart(startupAbort.signal);
      if(this.closed)throw stoppedError();
      if(startupAbort.signal.aborted)throw abortError(startupAbort.signal);
      return await (this.readyPromise=this._start(startupAbort.signal));
    } catch (error) {
      // All callers share this flight; release a failed start's pool reservation exactly once.
      this.onStartError?.(error);
      throw error;
    }
  })();
  state.flight=flight;
  this.startFlights.add(flight);
  this.startFlight=flight;
  this.startFlightState=state;
  const cleanup=()=>{
    this.startAbort.signal.removeEventListener("abort",stopped);
    this.startFlights.delete(flight);
    this.startFlight=[...this.startFlights].at(-1)||null;
    if(this.startFlightState===state)this.startFlightState=null;
  };
  flight.then(cleanup,cleanup);
  return joinFlight(state,caller);
}

async _start(startupSignal) {
  if (startupSignal?.aborted) throw abortError(startupSignal);
  // A failed or aborted start can clear this.proc before the old process exits.
  while (this.dying.size) {
    await awaitSignal(Promise.all([...this.dying]), startupSignal);
    if (this.closed) throw stoppedError();
    if (startupSignal?.aborted) throw abortError(startupSignal);
  }
  const home = process.env.HOME || "/root", parent = this.launchCwd;
  const extraPath = assistantSearchPaths(home).join(delimiter);
  const launchPATH = launchPath(this.env.PATH ?? `${extraPath}${delimiter}${process.env.PATH || ""}`, parent);
  const childEnv = { ...process.env };
  for (const k of this.unsetEnv) delete childEnv[k];
  Object.assign(childEnv, this.env, { PATH: launchPATH });
  if (childEnv.ANTIGRAVITY_CLI_CONFIG_DIR && !isAbsolute(childEnv.ANTIGRAVITY_CLI_CONFIG_DIR)) {
    childEnv.ANTIGRAVITY_CLI_CONFIG_DIR = parent + sep + childEnv.ANTIGRAVITY_CLI_CONFIG_DIR;
  }
  Object.assign(childEnv, fileSignInEnv(childEnv));

  const directory = mkdtempSync(join(tmpdir(), "persona-agy-"));
  const launchDirectory = isAbsolute(directory) ? directory : parent + sep + directory;
  const nativeLog = join(launchDirectory, "native.log");
  const paths = { directory: launchDirectory, file: nativeLog };
  let child;
  try {
    writeFileSync(nativeLog, "", { mode: 0o600 });
    const args = [...this.args, "--log-file", nativeLog];
    const launch = this.proxy ? this.proxy.command(this.bin, args, childEnv) : { bin: this.bin, args, env: childEnv };
    paths.workspace = reserveAssistantCwd(launchDirectory, this.assistantCwd);
    child = spawn(launch.bin, launch.args, {
      cwd: paths.workspace?.path ?? launchDirectory, stdio: ["pipe", "pipe", "pipe"], env: launch.env,
    });
  } catch (error) {
    this._removeLaunchPaths(paths);
    throw error;
  }
  this.proc=child,this.nativeLogs.set(child,paths),this.loadedSessions.clear(),child.on("error",err=>{this.log(`agy acp process error: ${err.message}`),this._forget(child,err),child.pid||this._removeNativeLog(child)}),createInterface({input:child.stdout,crlfDelay:1/0}).on("line",line=>{const trimmed=line.trim();if(!trimmed)return;let msg;try{msg=JSON.parse(trimmed)}catch{return}this._onMessage(msg,child)}),child.stderr.on("data",chunk=>{if(this.oauthAuthChildren?.has(child))return;const s=String(chunk).trim();s&&this.log(`agy acp stderr: ${s}`)}),child.stdin.on("error",err=>{this.log(`agy acp stdin error: ${err.message}`),this._forget(child,err)&&this._kill(child)}),child.on("exit",(code,sig)=>{this.log(`agy acp exited (code=${code}, sig=${sig})`),this._forget(child,new Error(`agy acp exited (${code??sig})`)),this._removeNativeLog(child)}),child.pid&&this.emit("process",child.pid);const stale=()=>{if(this.closed)throw stoppedError();if(startupSignal?.aborted)throw abortError(startupSignal);if(this.proc!==child)throw new Error("agy acp process changed during startup")};let init;try{init=await this._rawCall("initialize",{protocolVersion:1,clientCapabilities:this.onElicitationRequest?{elicitation:{form:{},url:{}}}:{},clientInfo:{name:"persona",version:"0.1.0"}},this.initTimeoutMs,startupSignal);stale();this.authMethods=Array.isArray(init?.authMethods)?init.authMethods.filter(m=>typeof m?.id==="string").map(m=>({id:m.id})):[];if(this.authMethod&&Array.isArray(init?.authMethods)&&init.authMethods.some(m=>m?.id===this.authMethod))await this._rawCall("authenticate",{methodId:this.authMethod},this.initTimeoutMs,startupSignal);stale()}catch(err){throw this._forget(child,err)&&this._kill(child),err}return this.agentVersion=init?.agentInfo?.version||"",this.supportsAdditionalDirectories=!!(init?.agentCapabilities?.sessionCapabilities?.additionalDirectories||init?.agentCapabilities?.session_capabilities?.additionalDirectories),init}_assertInboxAttested(){if(!this.inbox&&!this.guest)return;if(!this.proc||!this.proc.pid||this.proc!==this.attestedProc||this.proc.pid!==this.attestedPid)throw new RpcError(this.guest?"Guest worker must be attested before loading or resuming a session":"Inbox worker must be attested before loading or resuming a session",this.guest?"guest_policy_error":"inbox_policy_error")}_forget(child,err){if(this.proc!==child)return!1;this.proc=null,this.readyPromise=null,this.attestedProc=null,this.attestedPid=0,this.loadedSessions.clear(),this.availableModels=null,this.authMethods=[],this.agentVersion="",this.supportsAdditionalDirectories=!1;const pending=[...this.pending.values()];this.pending.clear();this.late.clear();for(const p of pending)p.reject(err);return this.emit("process",0),!0}_kill(child){try{child.stdin?.end()}catch{}if(!child.pid||child.exitCode!==null||child.signalCode!==null)return Promise.resolve();const gone=new Promise(resolve=>{const timer=setTimeout(()=>{if(!(child.exitCode!==null||child.signalCode!==null)){this.log(`agy acp did not exit ${this.killGraceMs}ms after SIGTERM, killing it`);try{child.kill("SIGKILL")}catch{}}},this.killGraceMs);timer.unref?.(),child.once("exit",()=>{clearTimeout(timer),resolve()});try{child.kill("SIGTERM")}catch{}});return this.dying.add(gone),gone.then(()=>{this.dying.delete(gone),this.emit("dyingSettled")}),gone}_send(obj){if(this.closed)throw stoppedError();if(!this.proc||!this.proc.stdin.writable)throw new Error("agy acp process is not writable");this.proc.stdin.write(`${JSON.stringify(obj)}
`)}_reply(child,obj){try{if(child&&child===this.proc&&child.stdin.writable){child.stdin.write(`${JSON.stringify(obj)}
`);return}this.log(`agy acp: dropped the answer to request ${obj.id}, the agy process that asked is gone`)}catch(err){this.log(`agy acp: could not answer request ${obj.id}: ${err?.message||err}`)}}_rawCall(method,params,timeoutMs=6e4,signal,late){if(signal?.aborted)return Promise.reject(abortError(signal));const id=this.nextId++;return new Promise((resolve,reject)=>{const inactivityMs=method==="session/prompt"&&timeoutMs===0?this.promptInactivityMs:0;let timer=timeoutMs>0?setTimeout(()=>{cleanup(),this.pending.delete(id),late&&this.late.set(id,late),reject(Object.assign(new Error(`agy acp ${method} timed out after ${timeoutMs}ms`),{acpTimeout:true}))},timeoutMs):null,permissions=0,backgroundWaiting=!1,onAbort;const cleanup=()=>{clearTimeout(timer),onAbort&&signal?.removeEventListener("abort",onAbort)};if(signal){onAbort=()=>{cleanup(),this.pending.delete(id),reject(abortError(signal))};if(signal.aborted)return onAbort();signal.addEventListener("abort",onAbort,{once:!0})}const activity=(permissionDelta=0)=>{clearTimeout(timer),permissions+=permissionDelta,!(permissions>0||backgroundWaiting||!this.pending.has(id))&&(timer=setTimeout(()=>{let background=!1;try{background=this.hasLiveBackground?.(params.sessionId)===!0}catch{}if(background){this.log(`agy acp: prompt idle for ${inactivityMs}ms but the session has live background work or a new report, keeping the wait (${params.sessionId})`),activity();return}cleanup(),this.pending.delete(id),this.log(`agy acp: prompt inactive for ${inactivityMs}ms, ending the hub-side wait without session/cancel (${params.sessionId})`),reject(Object.assign(new Error(`Antigravity prompt inactive for ${inactivityMs}ms`),{promptInactive:!0}))},inactivityMs))};this.pending.set(id,{resolve:res=>{cleanup(),resolve(res)},reject:err=>{cleanup(),reject(err)},...inactivityMs>0?{sessionId:params.sessionId,activity,setBackgroundWaiting:paused=>{backgroundWaiting=!!paused,activity()}}:{}}),inactivityMs>0&&activity();try{this._send({jsonrpc:"2.0",id,method,params})}catch(err){cleanup(),this.pending.delete(id),reject(err)}})}notify(method,params,path=""){if(method==="session/cancel"){this.log(`agy acp: sending session/cancel for ${params?.sessionId} (path=${path||"unspecified"})`);for(const attempt of this.promptAttempts)attempt.sessionId===params?.sessionId&&(attempt.cancelled=true)}if(!this.proc||!this.proc.stdin.writable)return!1;try{return this._send({jsonrpc:"2.0",method,params}),!0}catch(err){return this.log(`agy acp: could not send ${method}: ${err.message}`),!1}}async call(method, params, timeoutMs = 6e4, opts = {}) {
  const signal = opts?.signal;
  if (signal?.aborted) throw abortError(signal);
  if ((this.inbox || this.guest) && INBOX_ATTESTED_METHODS.has(method)) this._assertInboxAttested();
  await this.ensureStarted(timeoutMs, opts);
  if (signal?.aborted) throw abortError(signal);
  if ((this.inbox || this.guest) && INBOX_ATTESTED_METHODS.has(method)) this._assertInboxAttested();
  const child = this.proc, recovery = this.authRecovery, generation = recovery.generation;
  const attempt = method === "session/prompt" ? { sessionId: params?.sessionId, started: false, cancelled: false } : null;
  if (attempt) this.promptAttempts.add(attempt);
  try {
    for (let retry = 0; retry < 2; retry++) {
      if (signal?.aborted) throw abortError(signal);
      const sentAt = Date.now();
      try {
        const result = await this._rawCall(method, params, timeoutMs, opts?.keepPendingOnAbort ? undefined : signal, opts?.late);
        // #21466: a completed session/prompt reached the model, which means agy's own quiet token refresh
        // succeeded on this pool even if our interactive oauth-personal attempt had paused. That is explicit
        // resume evidence for the once-per-outage pause (session/list and other non-model calls do not resume).
        if (method === "session/prompt" && this.authRecovery?.resume) this.authRecovery.resume("prompt-completed");
        return result;
      } catch (error) {
        if (signal?.aborted) throw abortError(signal);
        if (!isAuthenticationRequired(error) || !this._canRefreshAuth() || !method.startsWith("session/")) {
          if (params?.sessionId && /session[ _-]?not[ _-]?found|invalid[ _-]?session|failed to read session|load it with session\/load/i.test(`${error.code ?? ""} ${error.message} ${JSON.stringify(error.data ?? "")}`)) {
            this.loadedSessions.delete(params.sessionId);
            error.invalidSession = true;
          }
          throw error;
        }
        if (attempt?.cancelled) throw nativeAuthError("cancelled");
        // An auth rejection is safe to replay only before any prompt activity and within the immediate rejection window.
        if (attempt && (attempt.started || Date.now() - sentAt > 1000)) {
          this.log(JSON.stringify({ event: "agy_native_auth_refresh", outcome: "prompt_not_replayed" }));
          throw nativeAuthError("prompt_started");
        }
        if (retry) throw recovery.fail("retry_exhausted", this.log);
        await recovery.refresh(generation, async limit => {
          if (this.closed || this.proc !== child) throw nativeAuthError("connection_changed");
          // Authentication stderr may contain sign-in URLs or delayed provider diagnostics.
          this.oauthAuthChildren ??= new WeakSet;
          this.oauthAuthChildren.add(child);
          try { await this._rawCall("authenticate", { methodId: "oauth-personal" }, limit); }
          catch (failure) {
            // End a potentially interactive authentication rather than leave it running after our deadline.
            if (failure?.acpTimeout && this._forget(child, nativeAuthError("timeout"))) this._kill(child);
            throw failure;
          }
          if (this.closed || this.proc !== child) throw nativeAuthError("connection_changed");
        }, this.log);
        if (signal?.aborted) throw abortError(signal);
        if (this.closed || this.proc !== child) throw nativeAuthError("connection_changed");
        if (attempt?.cancelled) throw nativeAuthError("cancelled");
        if (attempt?.started) throw nativeAuthError("prompt_started");
      }
    }
  } finally { if (attempt) this.promptAttempts.delete(attempt); }
}
_canRefreshAuth() {
  return !this.authMethod && isNativeOAuthChannel(this.channelSpec) && this.authMethods.some(method => method.id === "oauth-personal");
}
_markPromptActivity(sessionId) {
  for (const attempt of this.promptAttempts) if (!sessionId || attempt.sessionId === sessionId) attempt.started = true;
}
_onMessage(msg,child){if(child===this.proc&&msg&&typeof msg=="object"&&!Array.isArray(msg)){if(msg.id!==void 0&&(msg.result!==void 0||msg.error!==void 0)){const entry=this.pending.get(msg.id);if(!entry){const late=this.late.get(msg.id);if(!late)return;this.late.delete(msg.id),msg.error===void 0&&late(msg.result);return}if(this.pending.delete(msg.id),msg.error){const err=new Error(msg.error.message||`ACP error ${msg.error.code}`);err.code=msg.error.code,msg.error.data!==void 0&&(err.data=msg.error.data),entry.reject(err)}else entry.resolve(msg.result);return}if(msg.id!==void 0&&msg.method){this._markPromptActivity(msg.params?.sessionId);this._onServerRequest(msg.id,msg.method,msg.params,child);return}if(msg.method==="session/update"&&msg.params&&typeof msg.params=="object"&&!Array.isArray(msg.params)){this._markPromptActivity(msg.params.sessionId);for(const prompt of this._activePrompts(msg.params.sessionId))prompt.setBackgroundWaiting?prompt.setBackgroundWaiting(!1):prompt.activity();this.recordContextWindow(msg.params),this.emit("update",msg.params)}}}recordContextWindow({sessionId,update}){if(!sessionId||update?.sessionUpdate!=="usage_update")return;const size=update.size;if(!Number.isSafeInteger(size)||size<0||size>2147483647)return;const session=this.loadedSessions.get(sessionId);(session?.contextWindow??0)!==size&&(this.loadedSessions.set(sessionId,{...session,contextWindow:size}),this.emit("contextWindowChanged",sessionId,size))}_activePrompts(sessionId){return[...this.pending.values()].filter(entry=>entry.activity&&entry.sessionId===sessionId)}async _onServerRequest(id,method,params,child){if(child!==this.proc){this._reply(child,{jsonrpc:"2.0",id,error:{code:-32e3,message:"agy acp process is gone"}});return}const prompts=method==="session/request_permission"||method==="elicitation/create"?this._activePrompts(params?.sessionId):[];for(const prompt of prompts)prompt.activity(1);try{if(method==="session/request_permission"&&this.onPermissionRequest){this.permissionRequests++;try{const result=await this.onPermissionRequest(params);this._reply(child,{jsonrpc:"2.0",id,result})}finally{this.permissionRequests--}return}if(method==="session/request_permission"){if(this.inbox||this.guest){this._reply(child,{jsonrpc:"2.0",id,result:{outcome:{outcome:"cancelled"}}});return}const opts=Array.isArray(params?.options)?params.options:[],allow=opts.find(o=>o?.kind==="allow_once"||o?.kind==="allow_always")||opts[0];this._reply(child,{jsonrpc:"2.0",id,result:allow?.optionId?{outcome:{outcome:"selected",optionId:allow.optionId}}:{outcome:{outcome:"cancelled"}}});return}if(method==="elicitation/create"){if(this.onElicitationRequest){this.permissionRequests++;try{const result=await this.onElicitationRequest(params);this._reply(child,{jsonrpc:"2.0",id,result})}finally{this.permissionRequests--}return}this._reply(child,{jsonrpc:"2.0",id,result:{action:"cancel"}});return}this._reply(child,{jsonrpc:"2.0",id,error:{code:-32601,message:`Method not found: ${method}`}})}catch(err){this._reply(child,{jsonrpc:"2.0",id,error:{code:-32e3,message:err?.message||"Internal error"}})}finally{for(const prompt of prompts)prompt.activity(-1)}}async listSessions(){const res=await this.call("session/list",{},2e4);return Array.isArray(res?.sessions)?res.sessions:[]}_removeNativeLog(child) {
  const paths = this.nativeLogs.get(child);
  this.nativeLogs.delete(child);
  if (paths) this._removeLaunchPaths(paths);
}
_removeLaunchPaths({ directory, workspace }) {
  try {
    rmSync(directory, { recursive: true, force: true });
  } catch (error) {
    this.log(`agy acp log cleanup: ${error.message}`);
  }
  if (workspace) {
    try {
      const current = lstatSync(workspace.path, { throwIfNoEntry: false });
      if (current?.dev === workspace.dev && current.ino === workspace.ino) {
        rmSync(workspace.path, { recursive: true, force: true });
      }
    } catch (error) {
      this.log(`agy acp cwd cleanup: ${error.message}`);
    }
  }
}
nativeLog(child=this.proc){const file=this.nativeLogs.get(child)?.file;try{return file?readFileSync(file,"utf8"):""}catch{return""}}startNative(child=this.proc){const state=this.nativeLogs.get(child);if(!(!state||this.nativePort(child)))return state.ready??=this.call("session/list",{},2e4).catch(error=>{throw delete state.ready,error})}nativePort(child=this.proc){const state=this.nativeLogs.get(child);if(!state?.port&&state?.file){const port=nativePortOf(readFileSync(state.file,"utf8"));port&&(state.port=port)}return state?.port}async nativeRequest(method,params){(this.inbox||this.guest)&&this._assertInboxAttested(),await this.ensureStarted(),(this.inbox||this.guest)&&this._assertInboxAttested();const child=this.proc,state=this.nativeLogs.get(child),portOf=()=>this.nativePort(child);if(!portOf()){if(!state)throw new Error("Antigravity did not expose its native conversation service");await this.startNative(child)}if(child!==this.proc)throw new Error("Antigravity process changed during the conversation operation");const port=portOf();if(!port||port>65535)throw new Error("Antigravity did not expose its native conversation service");const body=JSON.stringify(params);return new Promise((resolve,reject)=>{const req=request({hostname:"127.0.0.1",port,path:`/exa.language_server_pb.LanguageServerService/${method}`,method:"POST",headers:{"Content-Type":"application/json","Connect-Protocol-Version":"1","Content-Length":Buffer.byteLength(body)}},res=>{const chunks=[];res.on("data",chunk=>chunks.push(chunk)),res.on("error",reject),res.on("end",()=>{if(child!==this.proc)return reject(new Error("Antigravity process changed during the conversation operation"));let value;try{value=JSON.parse(Buffer.concat(chunks).toString("utf8"))}catch(error){return reject(res.statusCode===404?nativeMethodMissing(this.agentVersion,method,404):res.statusCode===200?error:new Error(`Antigravity conversation service returned ${res.statusCode}`))}const obj=value&&typeof value=="object"&&!Array.isArray(value)?value:null;if(res.statusCode!==200)return reject(obj?.code==="unimplemented"?nativeMethodMissing(this.agentVersion,method,res.statusCode):Object.assign(new Error(obj?.message||`Antigravity conversation service returned ${res.statusCode}`),{code:obj?.code}));if(!obj)return reject(new Error("Antigravity conversation service returned a non-object JSON payload"));resolve(obj)})});req.setTimeout(15e3,()=>req.destroy(new Error("Antigravity conversation operation timed out"))),req.on("error",reject),req.end(body)})}async newSession({cwd,mcpServers=[],additionalDirectories=[]},{timeoutMs=3e4,signal,onLateSession}={}){if(signal?.aborted)throw abortError(signal);if((this.inbox||this.guest)&&Array.isArray(mcpServers)&&mcpServers.length>0)throw new RpcError(this.guest?"Guest session/new cannot inject MCP servers before attestation":"Inbox session/new cannot inject MCP servers before attestation",this.guest?"guest_policy_error":"inbox_policy_error");const extraDirs=(Array.isArray(additionalDirectories)?additionalDirectories.filter(Boolean):[]).map(dir=>sessionPath(dir,this.launchCwd)),params={cwd:sessionPath(cwd,this.launchCwd),mcpServers,...extraDirs.length>0?{additionalDirectories:extraDirs}:{}};let aborted=!1,rolledBack=!1;const rollbackLate=id=>{if(!rolledBack&&id){rolledBack=!0,this.loadedSessions.delete(id),onLateSession?.(id)}};const tracked=this.call("session/new",params,timeoutMs,{signal,keepPendingOnAbort:!0,late:res=>rollbackLate(res?.sessionId)}).then(res=>{if(res?.sessionId){if(aborted||signal?.aborted)return rollbackLate(res.sessionId),res;this.loadedSessions.set(res.sessionId,{...this.loadedSessions.get(res.sessionId),mcpKey:JSON.stringify(mcpServers),extraDirsKey:JSON.stringify(extraDirs)}),res.models?.availableModels&&(this.availableModels=res.models.availableModels)}return res});if(!signal)return tracked;let onAbort;const abortPromise=new Promise((_,reject)=>{onAbort=()=>{aborted=!0,reject(abortError(signal))};signal.aborted?onAbort():signal.addEventListener("abort",onAbort,{once:!0})});tracked.catch(()=>{(aborted||signal?.aborted)&&onLateSession?.("")});try{const res=await Promise.race([tracked,abortPromise]);if(signal.aborted)throw aborted=!0,rollbackLate(res?.sessionId),abortError(signal);return res}finally{signal.removeEventListener("abort",onAbort)}}async ensureSessionLoaded(sessionId,cwd,mcpServers=[],additionalDirectories=[],opts={}){const signal=opts?.signal;if(signal?.aborted)throw abortError(signal);(this.inbox||this.guest)&&this._assertInboxAttested(),await this.ensureStarted(0,opts);if(signal?.aborted)throw abortError(signal);(this.inbox||this.guest)&&this._assertInboxAttested();const extraDirs=(Array.isArray(additionalDirectories)?additionalDirectories.filter(Boolean):[]).map(dir=>sessionPath(dir,this.launchCwd)),extraDirsKey=JSON.stringify(extraDirs),mcpKey=JSON.stringify(mcpServers),loaded=this.loadedSessions.get(sessionId);if(loaded&&(mcpServers.length>0||loaded.mcpKey)&&(mcpServers.length===0||loaded.mcpKey===mcpKey)&&loaded.extraDirsKey===extraDirsKey)return;const sessionCwd=sessionPath(cwd,this.launchCwd),params={sessionId,cwd:sessionCwd&&existsSync(sessionCwd)?sessionCwd:process.env.HOME||"/tmp",mcpServers,...extraDirs.length>0?{additionalDirectories:extraDirs}:{}},res=await this.call("session/resume",params,3e4,opts);if(signal?.aborted)throw abortError(signal);return this.loadedSessions.set(sessionId,{...this.loadedSessions.get(sessionId),mcpKey,extraDirsKey}),res?.models?.availableModels&&(this.availableModels=res.models.availableModels),res}async setModel(sessionId,modelId,timeoutMs=15e3,opts={}){if(modelId)return this.call("session/set_model",{sessionId,modelId},timeoutMs,opts)}async setMode(sessionId,modeId,timeoutMs=15e3,opts={}){if(modeId)try{return await this.call("session/set_mode",{sessionId,modeId},timeoutMs,opts)}catch(err){if(opts?.signal?.aborted)throw err;if(err?.code!==-32601&&!/method not found/i.test(err?.message||""))throw err;if(modeId==="default")return;throw Object.assign(new Error(`This Antigravity CLI (agy) is too old to switch to the "${modeId}" mode: it has no session/set_mode. Please update agy.`),{code:err.code,modeUnsupported:!0})}}async setConfigOption(sessionId,configId,value,opts={}){if(!(!configId||value===void 0||value===""))return this.call("session/set_config_option",{sessionId,configId,value},15e3,opts)}async prompt(sessionId,promptBlocks){return this.call("session/prompt",{sessionId,prompt:promptBlocks},0)}setPromptPaused(sessionId,paused){let touched=!1;for(const prompt of this._activePrompts(sessionId))prompt.setBackgroundWaiting&&(prompt.setBackgroundWaiting(paused),touched=!0);return touched}async cancel(sessionId,path="cancel"){this.notify("session/cancel",{sessionId},path)}async closeSession(sessionId,{noSpawn=!1}={}){if(this.loadedSessions.delete(sessionId),noSpawn){if(!this.proc||this.closed)return{};try{return await this._rawCall("session/close",{sessionId},1e4)}catch(error){if(error?.authRecovery)throw error;return{}}}if((this.inbox||this.guest)&&!this.proc)return{};try{return await this.call("session/close",{sessionId},1e4)}catch(error){if(error?.authRecovery)throw error;return{}}}recycle(reason="agy acp recycled",quiet=!1){const child=this.proc;return!child||!this._forget(child,new Error(reason))?Promise.resolve():(quiet||this.log(`agy acp: replacing the process (${reason})`),this._kill(child))}stop(){this.startAbort.abort();this.closed=!0;const child=this.proc;return child&&(this._forget(child,stoppedError()),this._kill(child)),Promise.all([...this.dying,...[...this.startFlights].map(f=>f.catch(()=>{}))]).then(()=>{})}}function promptInactivityFromEnv(){const raw=process.env.PERSONA_AGY_PROMPT_INACTIVITY_MS;if(raw===void 0||raw==="")return 8*6e4;const n=Number(raw);return Number.isFinite(n)&&n>=0?Math.floor(n):8*6e4}function stoppedError(){return new Error("agy acp client stopped")}
// The log keeps its existing temporary path for the node's native status probe.
// Reserve a fresh empty workspace at a reusable name, with no existing path to trust.
function reserveAssistantCwd(logDirectory, name) {
  if (!name || !process.geteuid) return;
  try {
    const parent = realpathSync(dirname(logDirectory));
    const { uid, mode } = statSync(parent);
    if ((uid !== 0 && uid !== process.geteuid()) || ((mode & 0o022) && !(mode & 0o1000))) return;
    const path = join(parent, name);
    mkdirSync(path, { mode: 0o700 });
    const { dev, ino } = lstatSync(path);
    return { path, dev, ino };
  } catch {
    // A concurrent launch, an orphan, or an unusable temp directory keeps the private per-launch cwd.
  }
}
export{AgyAcpClient};
