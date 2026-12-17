// The approval page: an app on another site asks the user, here on the
// user's own node, to approve something with the root passkey.
//
// Protocol (see docs/keys.md): this page posts { type: 'ibc-ready', apiVersion,
// minApiVersion } to its opener; the app answers with a request, which always
// carries the API version it speaks (apiVersion, from minApiVersion to
// apiVersion) and its key (appKey, a P-256 public key, hex),
// and may carry the app's name (appName, at most 64 characters), which the
// page shows next to the app's site: the app claims the name, the browser
// vouches for the site:
//   { type: 'connect', appKey }            who the user is: connects the app, with no permissions
//   { type: 'trust', sources, appKey }     trust the app with contract sources, once
//   { type: 'deploy', source, contract, name, constructor, protocol, public, exclude, appKey }
//   { type: 'permit', contract, public, exclude, appKey }   permissions on an existing contract
//   { type: 'call', contract, method, values, at, appKey }
//   { type: 'leave', contract, appKey }   leave a contract
//   { type: 'read', contract, method, values, at, appKey }
//   { type: 'join', contract, source, contractName, memberNode, memberAgent, guest, public, exclude, appKey }
// A source is the contract's Solidity files, by path ({ "Main.sol": "…" }).
// A trust request lists sources, each { source, contract, public, exclude }:
// the user trusts the app to read, to call every function but those it
// excludes, to deploy the source, and to join and leave its contracts,
// without asking; public asks to also let it make the user's copies public,
// or private again. The user may leave a source out. Creating, joining and
// leaving are chosen once, for every source the user includes; reading,
// writing and public, for each. One signature covers it all: a consent for
// each included source (with the global choices), and the grants the node
// signs under.
// contractName (contract, in a trust) names the contract in a source ("Name"
// or "path:Name") if it has several. method names a function of the source,
// by name or signature; at, the address of the contract it runs on (default:
// the root contract). exclude lists functions, by name or signature.
// A join carries the contract's source: the user reads it here, all its
// files, and signs the join (which names the source's hash), the app's
// permissions and the public choice at once. The page answers as soon as the
// join is sent; its outcome reaches the app as a join_contract event.
// public (a boolean) proposes whether anyone may read the user's copy of the
// contract (public_read); the user decides here. Unless proposed, it is off
// (deploy, join) or unchanged (permit). It also proposes letting the app
// change that later, in the app's permissions for the source.
// This page replies { type: 'ibc-done', result } or { type: 'ibc-denied', reason }.
// The app's site (its origin, which the browser vouches for) is what the user
// sees and what the node records.
// A user with no identity on this node yet can create one here, or sign in.
import {
  $, el, status, errorText, loadIdentity, connect, rootSigner, signIn, createIdentity, isKnown, reregister,
  pretty, short, sourceHashOf, sourcePaths, showSource, writeFunctions, permissionItems, registerPermission,
  functionOf, functionChecklist, contractName, visibleName, fileNames,
} from './app.mjs';
import { API_VERSION, MIN_API_VERSION, describe, digestOf, newTransaction, nonce, now, signBatch, toHex } from './js/index.js';

const opener = window.opener;
let origin;
let request;

if (!opener) {
  status($('#status'), 'An app opens this page to ask for your approval; there is nothing to approve here.', 'bad');
} else {
  window.addEventListener('message', onMessage);
  opener.postMessage({ type: 'ibc-ready', apiVersion: API_VERSION, minApiVersion: MIN_API_VERSION }, '*');
}

const reply = (message) => opener.postMessage(message, origin);
const deny = (reason) => {
  reply({ type: 'ibc-denied', reason });
  window.close();
};

const isStrings = (a) => Array.isArray(a) && a.every((x) => typeof x === 'string');
const optional = (v, check) => v === undefined || check(v);

// An app of any version from MIN_API_VERSION to API_VERSION.
const speaksOurs = (v) => Number.isInteger(v) && MIN_API_VERSION <= v && v <= API_VERSION;

function valid(r) {
  const known = ['connect', 'trust', 'deploy', 'permit', 'call', 'read', 'join', 'leave'];
  if (!r || !speaksOurs(r.apiVersion) || !known.includes(r.type) || !/^0x04[0-9a-fA-F]{128}$/.test(r.appKey ?? '')) return false;
  if (!optional(r.appName, (v) => typeof v === 'string' && v.length <= 64)) return false;
  if (r.type === 'connect') return true;
  if (!optional(r.exclude, isStrings) || !optional(r.public, (v) => typeof v === 'boolean')) return false;
  if (r.type === 'trust') {
    return Array.isArray(r.sources) && r.sources.length > 0 && r.sources.length <= 20 && r.sources.every((s) => s && isSource(s.source) &&
      optional(s.contract, (v) => typeof v === 'string') && optional(s.public, (v) => typeof v === 'boolean') && optional(s.exclude, isStrings));
  }
  if ((r.type === 'join' || r.type === 'deploy') && !isSource(r.source)) return false;
  if (r.type === 'join' && r.contractName !== undefined && typeof r.contractName !== 'string') return false;
  if ((r.type === 'call' || r.type === 'read') && (typeof r.method !== 'string' || (r.at !== undefined && !/^0x[0-9a-fA-F]{40}$/.test(r.at)))) return false;
  return r.type === 'deploy' || typeof r.contract === 'string';
}

/** Whether s is a source: files (text) by path, at least one. */
function isSource(s) {
  return !!s && typeof s === 'object' && !Array.isArray(s) && Object.keys(s).length > 0 &&
    Object.values(s).every((v) => typeof v === 'string');
}

async function onMessage(e) {
  if (e.source !== opener || request || !valid(e.data)) return;
  request = e.data;
  origin = e.origin;
  $('#site').textContent = new URL(origin).host;
  $('#site').classList.remove('hidden');
  $('#deny').addEventListener('click', () => deny('the user denied'));
  let identity = await loadIdentity();
  if (!identity) {
    // This browser has no identity on this node: sign in with the passkey, or create one.
    $('#title').textContent = `${new URL(origin).host} asks for your approval`;
    $('#sign-in-box').classList.remove('hidden');
    const begin = (fn) => async () => {
      $('#sign-in').disabled = $('#create-identity').disabled = true;
      try {
        ({ identity } = await fn());
        $('#sign-in-box').classList.add('hidden');
        status($('#status'), '');
        await show(identity);
      } catch (err) {
        status($('#status'), errorText(err), 'bad');
        $('#sign-in').disabled = $('#create-identity').disabled = false;
      }
    };
    $('#sign-in').addEventListener('click', begin(signIn));
    $('#create-identity').addEventListener('click', begin(() => createIdentity($('#new-name').value.trim() || 'me')));
    return;
  }
  await show(identity);
}

async function show(identity) {
  const host = new URL(origin).host;
  $('#who').textContent = `Agent ${identity.agent}`;
  try {
    let ibc = await connect(identity);
    if (!(await isKnown(ibc))) ibc = await renew(identity);
    const handler = {
      connect: showConnect, trust: showTrust, deploy: showDeploy, permit: showPermit, call: showCall, read: showRead, join: showJoin,
      leave: showLeave,
    }[request.type];
    const approveFn = await handler(ibc, identity, host);
    $('#buttons').classList.remove('hidden');
    $('#approve').focus();
    $('#approve').addEventListener('click', async () => {
      $('#approve').disabled = $('#deny').disabled = true;
      try {
        status($('#status'), 'Approve with your passkey…');
        const result = await approveFn();
        reply({ type: 'ibc-done', result: { ...result, agent: identity.agent } });
        status($('#status'), 'Done. You can close this window.', 'ok');
        setTimeout(() => window.close(), 800);
      } catch (err) {
        status($('#status'), errorText(err), 'bad');
        $('#approve').disabled = $('#deny').disabled = false;
      }
    });
  } catch (err) {
    status($('#status'), errorText(err), 'bad');
  }
}

/**
 * The node does not know this browser's identity (any more): the user
 * registers again, with one approval, and the request continues.
 */
function renew(identity) {
  $('#renew-box').classList.remove('hidden');
  return new Promise((resolve) => {
    $('#renew').addEventListener('click', async () => {
      $('#renew').disabled = true;
      try {
        status($('#status'), 'Approve with your passkey…');
        const ibc = await reregister(identity);
        $('#renew-box').classList.add('hidden');
        status($('#status'), '');
        resolve(ibc);
      } catch (err) {
        status($('#status'), errorText(err), 'bad');
        $('#renew').disabled = false;
      }
    });
  });
}

function details(rows) {
  $('#details').replaceChildren(...rows.filter(([, v]) => v !== undefined && v !== '').flatMap(([k, v]) => [
    el('dt', {}, k), el('dd', {}, v),
  ]));
  $('#details').classList.remove('hidden');
}

/** Shows the summary: lines of { text, kind }, kind '' (allowed), 'ask' or 'public'. */
function summary(lines) {
  $('#summary').replaceChildren(...lines.map(({ text, kind = '' }) => el('li', { class: kind }, text)));
  $('#summary').classList.toggle('hidden', lines.length === 0);
}

/** The source's files, for the details: their names, shown safely. */
function filesRow(source) {
  const paths = sourcePaths(source);
  if (!paths.length) return ['Source files', undefined];
  const odd = paths.some((p) => visibleName(p).odd);
  return ['Source files', el('span', {}, fileNames(paths), ` (${paths.length})`,
    odd ? el('span', { class: 'hint name-warn' }, ' Some names have invisible or unusual characters, shown as their codes (‹U+…›).') : '')];
}

/** A "Show the code" toggle for a source, in container; returns its nodes. */
function codeToggle(source) {
  const n = Object.keys(source ?? {}).length;
  if (!n) return [];
  const code = el('div', { class: 'hidden' });
  showSource(code, source);
  const label = n > 1 ? `Show the code (${n} files)` : 'Show the code';
  const button = el('button', { type: 'button', class: 'link' }, label);
  button.addEventListener('click', () => {
    button.textContent = code.classList.toggle('hidden') ? label : 'Hide the code';
  });
  return [el('p', {}, button), code];
}

function showCode(source) {
  if (!source || !Object.keys(source).length) return;
  showSource($('#code'), source);
  const n = Object.keys(source).length;
  $('#show-code').textContent = n > 1 ? `Show the code (${n} files)` : 'Show the code';
  $('#code-toggle').classList.remove('hidden');
  $('#show-code').addEventListener('click', () => {
    const hidden = $('#code').classList.toggle('hidden');
    $('#show-code').textContent = hidden ? (n > 1 ? `Show the code (${n} files)` : 'Show the code') : 'Hide the code';
  });
}

/**
 * What the node knows of the app (by its site): its record, and whether this
 * browser's key is one of its devices.
 */
async function siteOf(ibc) {
  const site = (await ibc.apps()).find((a) => a.app === origin) ?? null;
  const known = Boolean(site?.keys?.includes(request.appKey.toLowerCase()));
  if (site && !known) {
    $('#what').append(el('span', { class: 'hint' }, ` This is a new browser for ${new URL(origin).host}: approving also connects it, with the permissions you gave it.`));
  }
  return { site, known };
}

/** The device message that connects this browser of an app the user approved before. */
function deviceItems(identity, { site, known }) {
  return site && !known
    ? [{ type: 'Device', message: { agent: identity.agent, app: origin, appKey: request.appKey, nonce: nonce() } }]
    : [];
}

/** Registers what the root signed: consents (and their grants), or a device. */
async function registerSigned(ibc, items, envs) {
  // Each consent is followed by its grants (permissionItems).
  let consent = -1;
  for (let i = 0; i <= items.length; i++) {
    if (i === items.length || items[i].type !== 'Grant') {
      if (consent >= 0) await registerPermission(ibc, items.slice(consent, i), envs.slice(consent, i));
      consent = i < items.length && items[i].type === 'Consent' ? i : -1;
    }
  }
  const device = items.findIndex((i) => i.type === 'Device');
  if (device >= 0 && !items.some((i) => i.type === 'Consent')) {
    await ibc.registerDevice({ device: items[device].message, signature: envs[device] });
  }
}

/**
 * Shows the choice of letting anyone read the user's copy; returns a reader of
 * it. current: what the node has (permit), else off.
 */
function publicForm(current = false) {
  $('#public').checked = typeof request.public === 'boolean' ? request.public : current;
  $('#public-box').classList.remove('hidden');
  return () => $('#public').checked;
}

/** The message that makes the user's copy of a contract public, or not. */
const publishItem = (ibc, contract, isPublic) => ({ type: 'Publish', message: ibc.publishing(contract, isPublic) });

/** Records a publish the root signed (in a batch). */
const registerPublish = (ibc, item, signature) => ibc.setPublic(item.message.contract, item.message.public,
  { publish: item.message, signature });

/** The signatures of the write functions that exclude names, by name or signature. */
function excluded(writes, exclude = []) {
  return new Set(writes.filter((f) => exclude.includes(f.signature) || exclude.includes(f.item.name)).map((f) => f.signature));
}

/** A function's short name, for summaries: "pay" for "pay(address,uint256)". */
const fnName = (signature) => signature.slice(0, signature.indexOf('('));

/** A checkbox with its label. */
function box(label, checked) {
  const input = el('input', { type: 'checkbox', checked });
  return { input, node: el('label', { class: 'check' }, input, label) };
}

/**
 * What the app may do without asking for every contract the user lets it
 * use (each included one): create, join and leave them. The user chooses
 * these once, not for each contract; the node still signs each under its
 * contract's consent, so a contract left out is never created or joined.
 * current: what the user chose for the app before (on for any it never
 * had). Returns its rows (at the same level as the contracts) and a reader.
 */
function globalPanel(site, onChange = () => {}) {
  const before = Object.values(site?.permissions ?? {});
  const had = (k) => before.length === 0 || before.every((p) => p[k]);
  const deploy = box('Create new contracts', had('deploy'));
  const join = box('Join contracts', had('join'));
  const leave = box('Leave contracts', had('leave'));
  const nodes = [deploy, join, leave].map((b) => el('div', { class: 'option' }, b.node));
  const choice = () => ({ deploy: deploy.input.checked, join: join.input.checked, leave: leave.input.checked });
  for (const b of [deploy, join, leave]) b.input.addEventListener('change', onChange);
  return { nodes, choice };
}

/**
 * What the app may do without asking in contracts of one source: read the
 * user's copies, write (the node signs the calls it chooses), and make the
 * copies public, or private again. As the app proposes it (everything on,
 * but the functions it excludes, and public unless it proposes it) or as the
 * user chose before (current). optional: a checkbox includes the contract or
 * leaves it out, for the app may not use it at all. Returns the block, and
 * readers of the choice.
 */
function sourcePanel(compiled, source, { proposePublic = false, exclude = [], current = null, guest = false, optional = false, onChange = () => {} }) {
  const name = contractName(compiled.contract);
  const writes = writeFunctions(compiled.abis);
  const asks = excluded(writes, exclude);
  const notes = Object.fromEntries([...asks].map((sig) => [sig, `${new URL(origin).host} asks you each time`]));
  const proposed = writes.map((f) => f.signature).filter((sig) => !asks.has(sig));
  const selected = current ? current.functions ?? [] : proposed;
  const include = optional ? el('input', { type: 'checkbox', checked: true, 'aria-label': `Let the app use ${name} contracts` }) : null;
  const read = box('Read your copies', current?.read ?? true);
  const write = box('Write: your node signs these calls for you', !current || selected.length > 0);
  const pub = box('Make your copies public (anyone may read them, without signing in), or private again', current?.public ?? proposePublic);
  const list = functionChecklist(writes, compiled.abis, selected.length ? selected : proposed, notes);
  const fns = el('div', { class: 'under' }, list.node);
  const included = () => !include || include.checked;
  const choice = () => ({ read: read.input.checked, public: !guest && pub.input.checked, functions: write.input.checked ? list.chosen() : [] });
  const asked = () => (included() ? writes.map((f) => f.signature).filter((sig) => !choice().functions.includes(sig)) : []);
  const fields = el('fieldset', { class: 'plain' },
    read.node, writes.length ? write.node : null, writes.length ? fns : null, guest ? null : pub.node, ...codeToggle(source));
  const title = el('span', { class: 'hint' });
  const retitle = () => {
    fields.disabled = !included();
    fns.classList.toggle('hidden', !write.input.checked);
    const c = choice();
    const ask = asked();
    const parts = [];
    if (!included()) parts.push('left out: it may not use these');
    else {
      parts.push(c.read ? 'reads' : 'no reads');
      if (writes.length) parts.push(ask.length === 0 ? 'writes' : ask.length === writes.length ? 'asks you before every write' : `asks you before ${ask.map(fnName).join(', ')}`);
    }
    title.textContent = parts.join(' · ');
    onChange();
  };
  const node = el('details', { class: 'source' },
    el('summary', {}, include, el('span', { class: 'name' }, name), title),
    el('div', {}, fields));
  for (const input of [include, read.input, write.input, pub.input, ...list.boxes]) input?.addEventListener('change', retitle);
  retitle();
  return { node, choice, asked, included, name, sourceHash: compiled.sourceHash };
}

/**
 * A contract of a trust request while its source compiles: its name (as the
 * app gives it, until the compiler names it) and its code, with a note.
 */
function pendingPanel(s) {
  const name = visibleName(contractName(s.contract) || Object.keys(s.source ?? {})[0] || 'contract').text;
  const note = el('span', { class: 'hint' }, 'compiling, please wait…');
  const node = el('details', { class: 'source' },
    el('summary', {}, el('span', { class: 'name' }, name), note),
    el('div', {}, el('fieldset', { class: 'plain' }, ...codeToggle(s.source))));
  return { node, failed: () => { note.textContent = 'could not be compiled'; } };
}

/** Shows the global options and the contracts' panels under "More details" (title, and a note after it). */
function showPanels(global, panels, { open = false, title = 'More details', note = '' } = {}) {
  $('#sources').replaceChildren(...global.nodes, ...panels.map((p) => p.node));
  moreTitle(title, note);
  $('#more').open = open;
  if (panels.length === 1) panels[0].node.open = true;
  $('#more').classList.remove('hidden');
}

/** The title of "More details", with a note after it. */
function moreTitle(title, note = '') {
  $('#more-title').replaceChildren(title, note ? el('span', { class: 'hint' }, ` · ${note}`) : '');
}

/** The summary lines of what panels let the app do. */
function panelSummary(panels) {
  const asked = [...new Set(panels.flatMap((p) => p.asked().map(fnName)))];
  return asked.length ? [{ text: `Asks you before: ${asked.join(', ')}`, kind: 'ask' }] : [];
}

/** The app's name, as the app gives it, shown safely; '' if it gives none. */
const appName = () => visibleName((request.appName ?? '').trim()).text;

async function showConnect(ibc, identity, host) {
  $('#title').textContent = `${host} wants to know who you are`;
  $('#what').textContent = 'It learns your agent id. It asks you here before it does anything in your name.';
  const app = await siteOf(ibc);
  return async () => {
    if (app.known) return {}; // this browser of the app is connected already
    const items = [{ type: 'Device', message: { agent: identity.agent, app: origin, appKey: request.appKey, nonce: nonce() } }];
    await registerSigned(ibc, items, await signBatch(rootSigner(identity), items));
    return {};
  };
}

async function showTrust(ibc, identity, host) {
  const name = appName();
  $('#title').textContent = `Do you trust the application ${name ? `${name} ` : ''}on ${origin}?`;
  $('#what').textContent = 'The app asks for your permission to modify your personal digital agent on your behalf.';
  const app = await siteOf(ibc);
  // Each source once, by its hash (computed here: no compiler needed).
  const seen = new Set();
  const sources = request.sources.filter((s) => {
    const h = sourceHashOf(s.source);
    return !seen.has(h) && seen.add(h);
  });
  // Every contract and its code show at once; each panel fills in as its
  // source compiles, and Trust waits for them all.
  const slots = sources.map((s) => pendingPanel(s));
  const panels = [];
  let global = null;
  const count = el('p', { class: 'lead count' });
  $('#what').after(count);
  // Every permission is an action: creating, joining and leaving (once for
  // all), and in each included contract, reading, each function, and public.
  const refresh = () => {
    if (!global) return;
    const g = global.choice();
    const chosen = panels.filter((p) => p.included());
    const actions = [g.deploy, g.join, g.leave].filter(Boolean).length + chosen.reduce((n, p) => {
      const c = p.choice();
      return n + (c.read ? 1 : 0) + c.functions.length + (c.public ? 1 : 0);
    }, 0);
    const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;
    const waiting = slots.length - panels.length;
    count.textContent = `The app asks your permission for ${plural(actions, 'action')} over ${plural(chosen.length, 'contract')}`
      + (waiting ? `, and ${plural(waiting, 'more contract')} still compiling.` : '.');
  };
  global = globalPanel(app.site, refresh);
  refresh();
  showPanels(global, slots);
  if (slots.length === 1) slots[0].node.open = false;
  $('#approve').textContent = 'Working…';
  $('#approve').disabled = true;
  $('#after').classList.remove('hidden');
  (async () => {
    try {
      for (const [i, s] of sources.entries()) {
        const compiled = await ibc.compile(s.source, s.contract ?? '');
        const panel = sourcePanel(compiled, s.source, {
          proposePublic: s.public === true, exclude: s.exclude, current: app.site?.permissions?.[compiled.sourceHash],
          optional: true, onChange: () => refresh(),
        });
        panel.node.open = slots[i].node.open;
        slots[i].node.replaceWith(panel.node);
        slots[i] = panel;
        panels.push(panel);
        refresh();
      }
      $('#approve').textContent = 'Trust';
      $('#approve').disabled = false;
    } catch (err) {
      for (const slot of slots) slot.failed?.();
      $('#approve').textContent = 'Trust';
      status($('#status'), errorText(err), 'bad');
    }
  })();
  return async () => {
    const chosen = panels.filter((p) => p.included());
    if (!chosen.length) {
      // Everything manual: the app is only connected, and asks the user each time.
      if (!app.known) {
        const items = [{ type: 'Device', message: { agent: identity.agent, app: origin, appKey: request.appKey, nonce: nonce() } }];
        await registerSigned(ibc, items, await signBatch(rootSigner(identity), items));
      }
      return { sources: [] };
    }
    const items = chosen.flatMap((p) => permissionItems(ibc, {
      app: origin, appKey: request.appKey, sourceHash: p.sourceHash, ...global.choice(), ...p.choice(),
    }));
    await registerSigned(ibc, items, await signBatch(rootSigner(identity), items));
    return { sources: chosen.map((p) => ({ sourceHash: p.sourceHash, public: p.choice().public })) };
  };
}

/**
 * The app's permissions for a source it has none for yet, under "More
 * details", with the summary of what they let it do; null if it has them.
 */
function newPermissions(app, compiled, source, { guest = false } = {}) {
  if (app.site?.permissions?.[compiled.sourceHash]) return null;
  const title = `Then, without asking you, ${new URL(origin).host} may use ${contractName(compiled.contract)} contracts`;
  let panel = null;
  const refresh = () => {
    const asked = panel.asked().map(fnName);
    moreTitle(title, asked.length ? `but asks you before ${asked.join(', ')}` : '');
  };
  panel = sourcePanel(compiled, source, {
    proposePublic: request.public === true, exclude: request.exclude, guest, onChange: () => panel && refresh(),
  });
  const global = globalPanel(app.site);
  showPanels(global, [panel]);
  refresh();
  $('#after').classList.remove('hidden');
  return { choice: () => ({ ...global.choice(), ...panel.choice() }) };
}

async function showDeploy(ibc, identity, host) {
  // Every object inherits a constructor: only the request's own counts.
  const ctor = Object.hasOwn(request, 'constructor') ? request.constructor : {};
  $('#title').textContent = `${host} wants to create a contract`;
  status($('#status'), 'Compiling the code on your node…');
  const compiled = await ibc.compile(request.source, request.contract ?? '');
  status($('#status'), '');
  const name = request.name || contractName(compiled.contract);
  $('#what').textContent = `A new ${contractName(compiled.contract)} contract, which you will own.`;
  details([['Contract', name], ['Arguments', Object.entries(ctor).map(([k, v]) => `${k}: ${pretty(v)}`).join(', ')],
    ['Who may join', admission(compiled.membership)], filesRow(request.source)]);
  showCode(request.source);
  const app = await siteOf(ibc);
  const panel = newPermissions(app, compiled, request.source);
  const isPublic = publicForm();
  const body = await ibc.deployBody({
    name, contract: compiled.contract, code: compiled.code, abis: compiled.abis, membership: compiled.membership,
    constructor: ctor, protocol: request.protocol, source: request.source, compiler: compiled.compiler,
  });
  return async () => {
    const items = panel
      ? permissionItems(ibc, { app: origin, appKey: request.appKey, sourceHash: compiled.sourceHash, ...panel.choice() })
      : deviceItems(identity, app);
    const tx = newTransaction({ contract: '', kind: 'deploy', agent: identity.agent, body: JSON.stringify(body) }, await ibc.frontier());
    // The contract's id is its deploy transaction's digest: the publish names it before it exists.
    const publish = isPublic() ? [publishItem(ibc, toHex(digestOf('Transaction', tx)), true)] : [];
    const envs = await signBatch(rootSigner(identity), [...items, ...publish, { type: 'Transaction', message: tx, label: describe(`deploy ${name}`, ctor) }]);
    await registerSigned(ibc, items, envs);
    const contract = await ibc.deploy(null, { tx, signature: envs[envs.length - 1] });
    if (publish.length) await registerPublish(ibc, publish[0], envs[items.length]);
    return { contract, sourceHash: compiled.sourceHash, public: publish.length > 0 };
  };
}

async function showPermit(ibc, identity, host) {
  const c = await ibc.contract(request.contract);
  if (!c?.id) throw new Error('You have no such contract on this node.');
  if (!c.source) throw new Error('This contract has no source on this node.');
  const sourceHash = sourceHashOf(c.source);
  $('#title').textContent = `${host} wants to use ${c.name || short(c.id)}`;
  $('#what').textContent = 'Choose what it may do without asking you. It asks you for everything else.';
  details([['Contract', c.name], ['Id', short(c.id)], filesRow(c.source)]);
  const app = await siteOf(ibc);
  const guest = c.role === 'guest';
  let panel = null;
  panel = sourcePanel({ contract: c.contract, abis: c.abis, sourceHash }, c.source, {
    proposePublic: request.public === true, exclude: request.exclude, current: app.site?.permissions?.[sourceHash], guest,
    onChange: () => panel && summary(panelSummary([panel])),
  });
  const global = globalPanel(app.site);
  summary(panelSummary([panel]));
  showPanels(global, [panel], { open: true, title: `What ${host} may do without asking` });
  const isPublic = guest ? null : publicForm(c.public === true);
  return async () => {
    const items = permissionItems(ibc, { app: origin, appKey: request.appKey, sourceHash, ...global.choice(), ...panel.choice() });
    const publish = isPublic && isPublic() !== (c.public === true) ? [publishItem(ibc, c.id, isPublic())] : [];
    const envs = await signBatch(rootSigner(identity), [...items, ...publish]);
    await registerSigned(ibc, items, envs);
    if (publish.length) await registerPublish(ibc, publish[0], envs[items.length]);
    return { contract: c.id, public: isPublic ? isPublic() : false };
  };
}

/**
 * Signs, with the root, a message of the request together with the device
 * message if this browser is new, and registers the device.
 */
async function signWithDevice(ibc, identity, app, item) {
  const items = [...deviceItems(identity, app), item];
  const envs = await signBatch(rootSigner(identity), items);
  await registerSigned(ibc, items, envs);
  return envs[envs.length - 1];
}

/**
 * A call's function, found in the contract's ABIs, and what to show of it:
 * the contract it runs on (at an address, or the root contract) and the
 * contracts of the source that have the function.
 */
function callDetails(c, f) {
  const at = request.at ? `${request.at}` : `${contractName(c.contract)} (the root contract)`;
  return [['Contract', c.name || short(request.contract)], ['Function', `${f.signature} — in ${f.contracts.map(contractName).join(', ')}`],
    ['Runs on', at], ['Arguments', Object.entries(request.values ?? {}).map(([k, v]) => `${k}: ${pretty(v)}`).join(', ')]];
}

/** A call in words: "pay to: 0x12…, amount: 20". */
const inWords = (name, values = {}) => [name, Object.entries(values).map(([k, v]) => `${k}: ${pretty(v)}`).join(', ')]
  .filter(Boolean).join(' — ');

async function showCall(ibc, identity, host) {
  const c = await ibc.contract(request.contract);
  if (!c?.id) throw new Error('You have no such contract on this node.');
  const f = functionOf(c.abis ?? {}, request.method);
  $('#title').textContent = inWords(f.item.name, request.values);
  $('#what').textContent = `${host} asks you to sign this in ${c.name || 'your contract'}: a transaction in your name, applied by all the contract's members.`;
  details(callDetails(c, f));
  const data = await ibc.encode(f.item, request.values ?? {});
  const app = await siteOf(ibc);
  return async () => {
    const tx = newTransaction({
      contract: request.contract, kind: 'call', agent: identity.agent,
      body: JSON.stringify(request.at ? { to: request.at, data } : { data }),
    }, await ibc.frontier(request.contract));
    const signature = await signWithDevice(ibc, identity, app, { type: 'Transaction', message: tx, label: describe(f.item.name, request.values ?? {}) });
    const event = await ibc.submit('POST', 'contract_write', { contract: request.contract, body: { tx, signature } });
    return { reply: event.reply, ...(event.error ? { error: event.error } : {}) };
  };
}

async function showRead(ibc, identity, host) {
  const c = await ibc.contract(request.contract);
  if (!c?.id) throw new Error('You have no such contract on this node.');
  const f = functionOf(c.abis ?? {}, request.method);
  $('#title').textContent = `${host} wants to read: ${f.item.name}`;
  $('#what').textContent = 'It reads, and changes nothing.';
  details(callDetails(c, f));
  const app = await siteOf(ibc);
  return async () => {
    const query = {
      agent: identity.agent, action: 'contract_read', target: identity.agent, contract: request.contract,
      body: JSON.stringify({ method: f.signature, values: request.values ?? {}, ...(request.at ? { to: request.at } : {}) }),
      time: now(), nonce: nonce(),
    };
    const signature = await signWithDevice(ibc, identity, app, { type: 'Query', message: query });
    return { value: await ibc.request('POST', 'contract_read', { contract: request.contract, body: { query, signature } }) };
  };
}

async function showLeave(ibc, identity, host) {
  const c = await ibc.contract(request.contract);
  if (!c?.id) throw new Error('You have no such contract on this node.');
  const name = c.name || short(c.id);
  $('#title').textContent = `Leave ${name}?`;
  $('#what').textContent = `${host} asks you to leave this contract. Your node stops taking part in it, and forgets its copy.`;
  details([['Contract', c.name], ['Id', short(c.id)]]);
  $('#approve').textContent = 'Leave';
  const app = await siteOf(ibc);
  return async () => {
    const tx = newTransaction({ contract: c.id, kind: 'leave', agent: identity.agent, body: '{}' }, await ibc.frontier(c.id));
    const signature = await signWithDevice(ibc, identity, app, { type: 'Transaction', message: tx, label: `leave ${name}` });
    const event = await ibc.submit('PUT', 'leave_contract', { body: { tx, signature } });
    return { reply: event.reply, ...(event.error ? { error: event.error } : {}) };
  };
}

/** Who may join, by the membership functions the contract defines. */
function admission(membership = []) {
  return membership.includes('approve_partner') ? 'whom the contract approves' : 'anyone a member invites';
}

async function showJoin(ibc, identity, host) {
  const guest = request.guest === true;
  $('#title').textContent = `${host} asks you to join a contract${guest ? ' as a guest' : ''}`;
  $('#what').textContent = guest
    ? 'You become a guest: your node sends your transactions and reads to the member\'s node, which you trust with them, and keeps no copy.'
    : 'You become a member: your node takes part in it, and receives its history.';
  // The node compiles the source, for its functions; once joined, it checks
  // that the source is the deployed contract's.
  status($('#status'), 'Compiling the code on your node…');
  const compiled = await ibc.compile(request.source, request.contractName ?? '');
  status($('#status'), '');
  details([['Contract', `${visibleName(compiled.contract).text} (${short(request.contract)})`],
    ['Through', `${request.memberNode} (${short(request.memberAgent)})`], filesRow(request.source)]);
  showCode(request.source);
  const sourceHash = sourceHashOf(request.source);
  const app = await siteOf(ibc);
  const panel = newPermissions(app, compiled, request.source, { guest });
  const isPublic = guest ? () => false : publicForm(); // a guest keeps no copy to show
  return async () => {
    const tx = newTransaction({
      contract: request.contract, kind: 'join', agent: identity.agent,
      body: JSON.stringify({ node: ibc.url, nodeKey: ibc.nodeKey, profile: '', sourceHash,
        ...(guest ? { guest: true, host: request.memberAgent } : {}) }),
    }, await ibc.frontier(request.contract));
    const items = panel
      ? permissionItems(ibc, { app: origin, appKey: request.appKey, sourceHash, ...panel.choice() })
      : deviceItems(identity, app);
    const publish = isPublic() ? [publishItem(ibc, request.contract, true)] : [];
    const envs = await signBatch(rootSigner(identity), [...items, ...publish, { type: 'Transaction', message: tx }]);
    await registerSigned(ibc, items, envs);
    // The node keeps the publish until it holds the user's copy.
    const id = await ibc.request('PUT', 'join_contract', {
      body: {
        tx, signature: envs[envs.length - 1], partner: { address: request.memberNode, agent: request.memberAgent },
        ...(publish.length ? { publish: { publish: publish[0].message, signature: envs[items.length] } } : {}),
      },
    });
    return { request: id, sourceHash };
  };
}
