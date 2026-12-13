// Run manually with node scripts/sync-bank.cjs [local Dubias checkout].
// Review the SDK and update all three pins together before taking another release.
// The service never fetches a detector. Only the verified binary is embedded.
const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');

const root = path.resolve(__dirname, '..');
const repo = 'Ikaleio/dubias';
const commit = 'dbd87fdc57e20a7f4409e54f24009154968ee680';
const bankSHA = 'b0b76b0c7b192b7e8a3fea3becb1245fd321e0f2c7c5e90215a7861d90690845';
const detectorSHA = '0dd5c242c23eeda1b936e200faaf665e54fca95e2787065127c005e6dd346236';
const sha256 = bytes => crypto.createHash('sha256').update(bytes).digest('hex');

async function read(file, expected) {
  let bytes;
  if (process.argv[2]) {
    bytes = fs.readFileSync(path.join(process.argv[2], 'data', file));
  } else {
    const url = 'https://raw.githubusercontent.com/' + repo + '/' + commit + '/data/' + file;
    const res = await fetch(url, { signal: AbortSignal.timeout(60000) });
    if (!res.ok) throw Error(file + ' HTTP ' + res.status);
    bytes = Buffer.from(await res.arrayBuffer());
  }
  if (sha256(bytes) !== expected) throw Error(file + ' SHA-256 mismatch for ' + commit);
  return bytes;
}

function save(file, bytes) {
  const target = path.join(root, file);
  if (fs.existsSync(target)) {
    if (fs.readFileSync(target).equals(Buffer.from(bytes))) return;
    const backup = path.join(root, '.artifacts', 'bank-sync', Date.now().toString(), file);
    fs.mkdirSync(path.dirname(backup), {recursive: true});
    fs.copyFileSync(target, backup);
  }
  fs.writeFileSync(target + '.tmp', bytes);
  fs.renameSync(target + '.tmp', target);
}

async function sync() {
  const bank = JSON.parse(await read('unified_bank.json', bankSHA));
  const detector = await read('shared_detector.bin', detectorSHA);
  for (const model of bank.models) delete model.frequency_references;
  const trimmed = JSON.stringify(bank);
  const provenance = 'data_ref/provenance.json';
  const previous = path.join(root, provenance);
  const last = fs.existsSync(previous) ? JSON.parse(fs.readFileSync(previous)) : {};
  const source = {
    repository: repo, commit, path: 'data/unified_bank.json', upstream_sha256: bankSHA,
    trimmed: 'models[].frequency_references removed; all other fields verbatim',
    trimmed_sha256: sha256(trimmed),
    detector_path: 'data/shared_detector.bin', detector_sha256: detectorSHA,
    reference_sha256: bank.reference_sha256,
    synced_at: last.commit === commit && last.synced_at || new Date().toISOString(),
    built_at: bank.built_at,
  };
  save('data_ref/unified_bank.json', trimmed);
  save('internal/fingerprint/shared_detector.bin', detector);
  save(provenance, JSON.stringify(source, null, 2) + '\n');
  console.log('Verified ' + bank.models.length + ' candidates at ' + commit +
    '. Run python3 scripts/convert_bank.py and verify the rankings before rebuilding.');
}
sync().catch(err => { console.error(err.message); process.exitCode = 1; });
