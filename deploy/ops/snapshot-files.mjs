// Windows and Linux share the same archive and authenticated .env format.
import { createCipheriv, createDecipheriv, createHash, pbkdf2Sync, randomBytes, scryptSync } from 'node:crypto';
import { createReadStream, lstatSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const header = Buffer.from('IOTENV22');
const manifest = 'MANIFEST_SHA256.txt';

export function seal(plain, password) {
  const salt = randomBytes(16), iv = randomBytes(12);
  const cipher = createCipheriv('aes-256-gcm', scryptSync(password, salt, 32), iv);
  const ciphertext = Buffer.concat([cipher.update(plain), cipher.final()]);
  return Buffer.concat([header, salt, iv, cipher.getAuthTag(), ciphertext]);
}

export function unseal(bytes, password) {
  if (!password) throw Error('Encrypted snapshot requires BACKUP_PASSPHRASE.');
  const kind = bytes.subarray(0, 8).toString('ascii');
  try {
    if (kind === 'IOTENV22') {
      const key = scryptSync(password, bytes.subarray(8, 24), 32);
      const opener = createDecipheriv('aes-256-gcm', key, bytes.subarray(24, 36));
      opener.setAuthTag(bytes.subarray(36, 52));
      return Buffer.concat([opener.update(bytes.subarray(52)), opener.final()]).toString('utf8');
    }
    // Read-only compatibility with v2.0.1 Windows and OpenSSL backups.
    // CBC lacks authentication. Only accept these from a trusted source.
    if (kind === 'IOTENV21' || kind === 'Salted__') {
      const win = kind === 'IOTENV21';
      const end = win || bytes.length % 16 === 8 ? 24 : 16;
      const key = pbkdf2Sync(password, bytes.subarray(8, end), 120000, 48, 'sha256');
      const iv = win ? bytes.subarray(24, 40) : key.subarray(32);
      const opener = createDecipheriv('aes-256-cbc', key.subarray(0,32), iv);
      const plain = Buffer.concat([opener.update(bytes.subarray(win ? 40 : end)), opener.final()]).toString('utf8');
      if (/^\w+=/m.test(plain) && !plain.includes('\ufffd')) return plain;
    }
  } catch { /* Do not expose any plaintext or secret material on failure. */ }
  throw Error('Cannot open encrypted .env. Verify backup format, integrity and passphrase.');
}

export function files(path, prefix = '') {
  if (!lstatSync(path).isDirectory()) throw Error('Expected a directory, links are unsupported: ' + path);
  const found = [];
  for (const name of readdirSync(path).sort()) {
    if (/[\r\n\\:]/.test(name)) throw Error('Unsupported snapshot file name.');
    const child = join(path, name);
    const info = lstatSync(child);
    if (info.isDirectory()) found.push(...files(child, prefix + name + '/'));
    else if (info.isFile()) found.push(prefix + name);
    else throw Error('Links and special files are not supported: ' + child);
  }
  return found;
}

async function entries(dir) {
  const result = [];
  for (const name of files(dir)) {
    if (name === manifest) continue;
    const hash = createHash('sha256');
    for await (const bytes of createReadStream(join(dir, name))) hash.update(bytes);
    result.push(hash.digest('hex') + '  ' + name);
  }
  return result;
}

export async function signFiles(dir) {
  writeFileSync(join(dir, manifest), (await entries(dir)).join('\n') + '\n', { flag: 'wx' });
}

export async function verifyFiles(dir) {
  const actual = (await entries(dir)).sort();
  const lines = readFileSync(join(dir, manifest), 'utf8').split(/\r?\n/).filter(Boolean);
  const expected = lines.map(line => line.replace(/^(\w{64})  \.\//, '$1  ')).sort();
  if (!actual.length || actual.length !== expected.length || actual.some((v,i) => v !== expected[i])) {
    throw Error('SHA-256 manifest mismatch: missing, changed or unexpected file. No restore performed.');
  }
  console.log('Verified SHA-256 for ' + actual.length + ' files.');
}
