/**
 * The server worker on a real cluster (docs/DEDICATED_SERVERS_PLAN.md, W6): beside the scheduled jobs, only watching,
 * then in their place, while servers crash, go silent and vanish, its leader is killed and a machine dies.
 *
 *   node scripts/cluster-trial/trial.mjs        (Docker running; k3d, or K3D=its path; kubectl; about 15 minutes)
 *
 * It makes and deletes a k3d cluster (vgn-worker-test) and a Compose project (vgn-cluster-trial, with the ports of
 * docker-compose.dev.yaml) of its own, and leaves your kubeconfig alone. cluster.yaml gives the worker the rights README.md asks for and
 * no others. KEEP=1 leaves both up. Logs go to VGN_TRIAL_DIR, or a temporary folder.
 */
import { execFileSync } from 'node:child_process';
import { mkdirSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

const HERE = import.meta.dirname, VGN = resolve(HERE, '../..');
const DIR = process.env.VGN_TRIAL_DIR ?? join(tmpdir(), 'vgn-cluster-trial');
mkdirSync(DIR, { recursive: true });
const K3D = process.env.K3D ?? 'k3d', PROJECT = 'vgn-cluster-trial', CLUSTER = 'vgn-worker-test', KC = join(DIR, 'kubeconfig');
const API = 'http://127.0.0.1:13000', KEY = 'vgn-dev-app-key', IMAGE = `${PROJECT}-app:latest`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const t0 = Date.now(), at = () => `${((Date.now() - t0) / 1000).toFixed(0).padStart(4)} s`;
const log = (...a) => console.log(at(), ...a);
const run = (cmd, args, opt = {}) => execFileSync(cmd, args, { encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'], maxBuffer: 1 << 26, ...opt });
/** k3d edits the default kubeconfig as it goes, even deleting a cluster that is not in it: give it ours. */
const k3d = (args) => run(K3D, args, { env: { ...process.env, KUBECONFIG: KC } });
const kube = (...a) => run('kubectl', ['--kubeconfig', KC, ...a]);
const apply = (doc) => run('kubectl', ['--kubeconfig', KC, 'apply', '-f', '-'], { input: JSON.stringify(doc) });
const compose = (...a) => run('docker', ['compose', '-p', PROJECT, '-f', 'docker-compose.dev.yaml', ...a], { cwd: VGN });
const fails = [];
const check = (name, ok, said) => { console.log(`${at()} ${ok ? 'PASS' : 'FAIL'} ${name}: ${said}`); if (!ok) fails.push(name); };

async function sql(q) {
  const r = await fetch('http://127.0.0.1:13800/sql', { method: 'POST', headers: { Accept: 'application/json', Authorization: `Basic ${Buffer.from('dev:dev').toString('base64')}`, 'surreal-ns': 'dev', 'surreal-db': 'vgn' }, body: q });
  const b = await r.json();
  const bad = Array.isArray(b) ? b.find((x) => x.status !== 'OK') : b;
  if (!r.ok || bad) throw new Error(JSON.stringify(bad ?? b));
  return b.map((x) => x.result);
}
async function call(method, path, token, body) {
  const headers = { 'Viral-Game-Network-AppKey': KEY, 'Content-Type': 'application/json' };
  if (token) headers['Viral-Game-Network-Token'] = token;
  const r = await fetch(API + path, { method, headers, body: body ? JSON.stringify(body) : undefined });
  const text = await r.text();
  if (!r.ok) throw new Error(`${method} ${path}: ${r.status} ${text.slice(0, 200)}`);
  return JSON.parse(text);
}
/** A lobby by a new guest; its name says what its server does (SERVER). */
async function host(name, app = 'served') {
  const { access_token: token } = await call('POST', '/auth/guest', undefined, { name: 'p' });
  const { data } = await call('POST', '/api/lobby/host', token, { name, app });
  const id = typeof data.id === 'string' ? data.id : `Lobby:${data.id?.ID ?? data.id?.id}`;
  return { id, label: id.replace(/^Lobby:/, ''), token, name, made: Date.now() };
}
const pods = () => Object.fromEntries(JSON.parse(kube('get', 'pods', '-n', 'vgn-app', '-o', 'json')).items.map((p) => [p.metadata.name, { uid: p.metadata.uid, phase: p.status.phase, leaving: !!p.metadata.deletionTimestamp, port: p.spec.containers[0].ports?.[0]?.hostPort, node: p.spec.nodeName }]));
const servers = async () => Object.fromEntries((await sql('SELECT * FROM Server;'))[0].map((s) => [s.guid, s]));
const lobbies = async () => (await sql('SELECT <string>record::id(id) AS label, name, server_error, server_attempts FROM Lobby;'))[0];
async function until(what, ms, is) {
  const from = Date.now();
  for (;;) {
    let v; try { v = await is(); } catch (e) { v = undefined; }
    if (v) return { took: (Date.now() - from) / 1000, v };
    if (Date.now() - from > ms) return undefined;
    await sleep(500);
  }
}
/** The backend's containers join the cluster's network: pods reach them by address. */
const ip = {};
const env = (job, extra = {}) => Object.entries({
  APP_ENV: 'development', APP_ADMIN_USERNAME: 'dev', APP_ADMIN_PASSWORD: 'dev-admin-password', VNET_JOB_NAME: job, VNET_KEY: KEY,
  VNET_TOKEN_KEY: 'vgn-dev-token-signing-key-0123456789abcdef', VNET_NAME: 'vgn-dev', VNET_HOST: ip.app, VNET_PORT: '3000', VNET_TOKEN_EXPIRE: '120',
  CACHE_ENDPOINT: `${ip.cache}:6379`, CACHE_USERNAME: '', CACHE_PASSWORD: '', STORE_ENDPOINT: `ws://${ip.store}:8000/rpc`, STORE_USERNAME: 'dev', STORE_PASSWORD: 'dev', STORE_DATABASE: 'dev',
  VNET_SERVER_CPU: '100m', VNET_SERVER_MEMORY: '64Mi', ...extra,
}).map(([name, value]) => ({ name, value }));
const deployment = (name, replicas, container) => ({
  apiVersion: 'apps/v1', kind: 'Deployment', metadata: { name, namespace: 'vgn-system' },
  spec: { replicas, selector: { matchLabels: { app: name } }, template: { metadata: { labels: { app: name } }, spec: { serviceAccountName: 'vgn', containers: [{ name: 'main', image: IMAGE, imagePullPolicy: 'Never', ...container }] } } },
});
const worker = (act) => deployment('worker', 2, { env: env('server_worker', act ? { VNET_SERVER_WORKER: 'act' } : {}), livenessProbe: { httpGet: { path: '/', port: 8081 }, periodSeconds: 10 } });
const JOBS = { lobby_server_provisioner: 3, lobby_server_stewardship: 10, lobby_stewardship: 15, monitoring: 5 };
const jobs = (n) => Object.entries(JOBS).forEach(([job, every]) => apply(deployment(job.replaceAll('_', '-'), n, { command: ['sh', '-c', `while true; do /app/app; sleep ${every}; done`], env: env(job) })));
const workerPods = () => JSON.parse(kube('get', 'pods', '-n', 'vgn-system', '-l', 'app=worker', '-o', 'json')).items;
const workerLogs = () => workerPods().map((p) => { try { return kube('logs', '-n', 'vgn-system', p.metadata.name).split('\n').map((l) => `${p.metadata.name.slice(-5)} ${l}`).join('\n'); } catch (e) { return `${p.metadata.name}: ${e.message}`; } }).join('\n');
const leader = () => { try { return JSON.parse(kube('get', 'lease', 'vgn-server-worker', '-n', 'vgn-app', '-o', 'json')).spec.holderIdentity; } catch { return undefined; } };

// The game server: reports every 5 s; its lobby's name says how it ends.
const SERVER = `
trap 'exit 0' TERM
case "$LOBBY_NAME" in empty*) ask='?players=0';; esac
tick() { wget -q -O /dev/null --header "Viral-Game-Network-Token: $VNET_SERVER_TOKEN" "http://$VNET_HOST:$VNET_PORT/api/host/$LOBBY_ID/tick$ask" || echo no tick; }
case "$LOBBY_NAME" in
  crash*) tick; sleep 2; exit 1;;
  short*) tick; sleep 8; exit 0;;
  silent*) tick; sleep 100000 & wait;;
esac
while true; do tick; sleep 5 & wait $!; done
`;
const COMMAND = `sh -c eval\${IFS}"$(echo\${IFS}${Buffer.from(SERVER).toString('base64')}|base64\${IFS}-d)"`;

async function setup() {
  log('backend up'); compose('up', '-d', '--build', 'store', 'cache', 'app');
  await until('backend', 180_000, async () => (await fetch(API)).status < 500);
  log('cluster up'); k3d(['cluster', 'create', CLUSTER, '--servers', '1', '--agents', '1', '--no-lb', '--kubeconfig-update-default=false', '--kubeconfig-switch-context=false', '--wait', '--timeout', '240s']);
  writeFileSync(KC, k3d(['kubeconfig', 'get', CLUSTER]));
  for (const name of ['app', 'cache', 'store']) {
    run('docker', ['network', 'connect', `k3d-${CLUSTER}`, `${PROJECT}-${name}-1`]);
    ip[name] = JSON.parse(run('docker', ['inspect', `${PROJECT}-${name}-1`]))[0].NetworkSettings.Networks[`k3d-${CLUSTER}`].IPAddress;
  }
  log('image in'); k3d(['image', 'import', IMAGE, '-c', CLUSTER]);
  run('kubectl', ['--kubeconfig', KC, 'apply', '-f', join(HERE, 'cluster.yaml')]);
  const now = new Date().toISOString();
  for (const [name, mode] of [['served', 'dedicated'], ['plain', 'none']])
    await sql(`CREATE Application CONTENT { name: '${name}', guid: '${name}', date_created: '${now}', image: 'busybox', version: '1.37', port: '4000', command: ${JSON.stringify(COMMAND)}, lobby_max_players: '4', lobby_max_persist: '30', server_mode: '${mode}' };`);
}

async function beside() {
  log('== beside the jobs: the worker only watches');
  apply(worker(false)); jobs(1);
  const ready = await until('ready', 120_000, () => leader() && workerPods().filter((p) => p.status.containerStatuses?.[0]?.ready).length === 2);
  check('observe.up', !!ready, `two copies up, ${leader()} leads`);
  if (!ready) throw new Error(`the worker is not up: ${workerLogs().slice(-600)}`);
  const made = [];
  for (const name of ['steady 1', 'steady 2', 'steady 3', 'crash', 'short', 'silent']) made.push(await host(name));
  made.push(await host('peer', 'plain'));
  for (let i = 0; i < 9; i++) {
    await sleep(20_000);
    const p = pods(), s = await servers();
    log(made.map((l) => `${l.name}:${p[l.label]?.phase ?? '-'}/${s[l.label]?.status ?? '-'}`).join('  '));
  }
  const text = workerLogs(); writeFileSync(join(DIR, 'observe.log'), text);
  check('observe.nothing', !/\]: (ending the pod|a pod for|closed) /.test(text), 'the watching worker did nothing itself');
  const would = [...text.matchAll(/would (.+) for Lobby:(\S+)/g)].map((m) => `${made.find((l) => l.label === m[2])?.name ?? m[2]} -> ${m[1]}`);
  check('observe.says', would.length >= 6, `it said ${would.length} times what it would do`);
  const jobsMade = made.filter((l) => l.name.startsWith('steady')).filter((l) => pods()[l.label]).length;
  check('jobs.work', jobsMade === 3, `the old jobs serve ${jobsMade} of 3 steady lobbies`);
  log('it would have:\n      ' + would.join('\n      '));
  check('observe.errors', !/ERROR|forbidden/i.test(text), (text.match(/.*(ERROR|forbidden).*/gi) ?? ['no errors']).slice(0, 3).join(' | ').slice(0, 500));
  return made;
}

async function takeOver(made) {
  log('== the change-over: jobs off, worker acts');
  const steady = made.filter((l) => l.name.startsWith('steady'));
  jobs(0);
  await until('jobs gone', 60_000, () => JSON.parse(kube('get', 'pods', '-n', 'vgn-system', '-o', 'json')).items.every((p) => p.metadata.labels.app === 'worker'));
  const before = pods();
  apply(worker(true)); kube('rollout', 'status', 'deployment/worker', '-n', 'vgn-system', '--timeout=180s');
  await until('lead', 60_000, () => workerPods().some((p) => p.metadata.name === leader()));
  await sleep(40_000);
  const after = pods(), s = await servers();
  check('take.kept', steady.every((l) => before[l.label] && before[l.label].uid === after[l.label]?.uid), `servers played on keep their pod: ${steady.map((l) => before[l.label]?.uid === after[l.label]?.uid)}`);
  check('take.known', steady.every((l) => s[l.label]?.status === 'Online' && s[l.label]?.state), `their records: ${steady.map((l) => `${s[l.label]?.status}/${s[l.label]?.state}`)}`);

  const fresh = [];
  for (let i = 0; i < 4; i++) fresh.push(await host(`steady new ${i}`));
  const from = Date.now();
  const got = await until('pods', 60_000, () => { const p = pods(); return fresh.every((l) => p[l.label]); });
  const online = await until('online', 120_000, async () => { const x = await servers(); return fresh.every((l) => x[l.label]?.state === 'ready' && x[l.label]?.status === 'Online'); });
  check('new.served', !!got && !!online, `4 new lobbies: pods after ${got?.took.toFixed(1)} s, all online after ${((Date.now() - from) / 1000).toFixed(1)} s`);
  const all = pods(), places = Object.values(all).filter((p) => !p.leaving).map((p) => `${p.node}:${p.port}`);
  check('new.ports', new Set(places).size === places.length, `every server its own place (${places.length})`);

  const victim = fresh[0]; const old = pods()[victim.label].uid;
  kube('delete', 'pod', victim.label, '-n', 'vgn-app', '--grace-period=0', '--force', '--wait=false');
  const back = await until('back', 90_000, async () => { const p = pods()[victim.label]; const r = (await servers())[victim.label]; return p && p.uid !== old && r?.status === 'Online' && r?.state === 'ready'; });
  check('lost.back', !!back, `a pod taken away: a new server online after ${back?.took.toFixed(1)} s`);
  // Where the time goes: the worker's part, or the cluster's.
  log(workerLogs().split('\n').filter((l) => l.includes(victim.label)).slice(-5).join('\n      '));

  // Killed as a crash would, with no word to the lease: its process, on its node.
  const lead = leader(), uids = pods();
  const node = workerPods().find((p) => p.metadata.name === lead).spec.nodeName;
  const killed = run('docker', ['exec', node, 'sh', '-c', `for p in /proc/[0-9]*; do if tr '\\0' '\\n' < $p/environ 2>/dev/null | grep -qx HOSTNAME=${lead} && [ "$(readlink $p/exe)" = /app/app ]; then kill -9 \${p#/proc/} && echo killed; fi; done`]).trim();
  const crashedLobby = await host('steady during a leader crash');
  const served = await until('served', 90_000, () => pods()[crashedLobby.label]);
  check('leader.crash', killed === 'killed' && !!served && served.took < 40, `the leader killed (${killed}): a lobby made then is served after ${served?.took.toFixed(1)} s, ${leader()} leads (${lead} did)`);
  const lead2 = leader();
  await until('two', 60_000, () => workerPods().filter((p) => p.status.containerStatuses?.[0]?.ready).length === 2);
  kube('delete', 'pod', lead2, '-n', 'vgn-system', '--wait=false');
  const orderly = await until('orderly', 60_000, () => leader() && leader() !== lead2 && leader());
  check('leader.stop', !!orderly && orderly.took < 10, `the leader stopped in order: ${orderly?.v} leads after ${orderly?.took.toFixed(1)} s`);
  const now = pods();
  check('leader.pods', [...steady, ...fresh].every((l) => uids[l.label]?.uid === now[l.label]?.uid), 'no server changed while the lead did');

  const empty = await host('empty');
  await until('empty up', 60_000, async () => (await servers())[empty.label]?.state === 'ready');
  await sql(`UPDATE type::record('${empty.id}') SET date_updated = '2020-01-01T00:00:00Z';`);
  const shut = await until('shut', 90_000, async () => !(await lobbies()).some((l) => l.label === empty.label) && !pods()[empty.label] && !(await servers())[empty.label]);
  check('expired.served', !!shut, `an empty server's lobby expired: lobby, pod and record gone after ${shut?.took.toFixed(1)} s`);
  const idle = made.find((l) => l.name === 'peer');
  await sql(`UPDATE type::record('${idle.id}') SET date_updated = '2020-01-01T00:00:00Z';`);
  const expired = await until('expired', 60_000, async () => !(await lobbies()).some((l) => l.label === idle.label));
  check('expired.closed', !!expired, `an unused lobby without a server closed after ${expired?.took.toFixed(1)} s`);

  // The second machine dies with servers on it. The worker moves off it first: this is about the servers.
  const agent = `k3d-${CLUSTER}-agent-0`;
  if (workerPods().some((p) => p.spec.nodeName === agent)) {
    kube('cordon', agent);
    for (const p of workerPods()) if (p.spec.nodeName === agent) kube('delete', 'pod', p.metadata.name, '-n', 'vgn-system');
    kube('uncordon', agent);
    await until('moved', 90_000, () => workerPods().filter((p) => p.status.containerStatuses?.[0]?.ready && p.spec.nodeName !== agent).length === 2);
  }
  const there = Object.entries(pods()).filter(([label, p]) => p.node === agent && [...steady, ...fresh].some((l) => l.label === label)).map(([label]) => label);
  run('docker', ['pause', agent]);
  const moved = there.length && await until('moved', 420_000, async () => { const p = pods(), r = await servers(); return there.every((l) => p[l]?.node && p[l].node !== agent && r[l]?.state === 'ready' && r[l]?.status === 'Online'); });
  check('node.dead', !!moved, `a machine with ${there.length} servers dies: all online on the other after ${moved ? moved.took.toFixed(0) : 'never,'} s`);
  if (!moved) { const p = pods(), r = await servers(); log(there.map((l) => `${JSON.stringify(p[l])} ${r[l]?.state} ${r[l]?.reason} ${r[l]?.attempts}`).join('\n      ')); }
  run('docker', ['unpause', agent]);

  await sleep(30_000);
  const text = workerLogs(); writeFileSync(join(DIR, 'act.log'), text);
  check('act.errors', !/ERROR|forbidden/i.test(text), (text.match(/.*(ERROR|forbidden).*/gi) ?? ['no errors']).slice(0, 4).join(' | ').slice(0, 700));
  const events = (await sql('SELECT count() FROM System_Event GROUP ALL;'))[0][0]?.count ?? 0;
  check('events', events > 0, `${events} cluster events recorded`);
  const end = await servers();
  for (const l of made) log(`${l.name}: ${end[l.label] ? `${end[l.label].status}/${end[l.label].state} tries ${end[l.label].attempts} ${end[l.label].reason ?? ''}` : 'no record'}`);
}

function clean() {
  for (const f of [() => compose('down', '--volumes'), () => k3d(['cluster', 'delete', CLUSTER])]) try { f(); } catch (e) { console.log(`cleanup: ${String(e.stderr ?? e.message).slice(0, 300)}`); }
}
try { await setup(); await takeOver(await beside()); } catch (e) { console.log(`${at()} ERROR ${e.message}\n${String(e.stderr ?? e.stack).slice(0, 1500)}`); fails.push('error'); try { writeFileSync(join(DIR, 'state.txt'), kube('get', 'pods,events', '-A') + workerLogs()); } catch {} }
if (!process.env.KEEP) clean();
console.log(fails.length ? `FAILED: ${fails.join(', ')}` : 'ALL PASS');
console.log(`logs in ${DIR}`);
process.exit(fails.length ? 1 : 0);
