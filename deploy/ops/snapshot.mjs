// v2.0.2 cross-platform backup / restore. Use the .ps1 or .sh entrypoints.
import { randomBytes } from 'node:crypto';
import {
  copyFileSync, cpSync, createReadStream, createWriteStream, existsSync, mkdirSync, mkdtempSync,
  readFileSync, readdirSync, renameSync, rmSync, statSync, writeFileSync
} from 'node:fs';
import { tmpdir } from 'node:os';
import { basename, dirname, join, resolve, sep } from 'node:path';
import { pipeline } from 'node:stream/promises';
import { fileURLToPath } from 'node:url';
import { parseEnv, parseArgs } from 'node:util';
import { createGunzip, createGzip } from 'node:zlib';
import { files, seal, signFiles, unseal, verifyFiles } from './snapshot-files.mjs';
import { connect, run } from './snapshot-pg.mjs';

const root = fileURLToPath(new URL('../../', import.meta.url));
const envPath = join(root, '.env');
const local = existsSync(envPath) ? readFileSync(envPath, 'utf8') : '';
const config = { ...parseEnv(local), ...process.env };
const text = ['mode','pgcontainer','nocobasevolume','pghost','pgport','dbname','dbuser','outputdir'];
const flags = ['compress','archive','recover-env','verify-only'];
const { values: args, positionals: [action, target, ...extra] } = parseArgs({
  allowPositionals: true, args: process.argv.slice(2).map(v => v.startsWith('--') ? v.toLowerCase() : v),
  options: Object.fromEntries([...text, ...flags].map(key => [key, {type: text.includes(key) ? 'string' : 'boolean'}]))
});
const id = randomBytes(6).toString('hex');
const copies = new Map([
  ['gateway_wal', 'data/gateway'], ['attachments', 'data/attachments'],
  ['backgrounds', 'data/backgrounds'], ['deploy/tiles', 'deploy/tiles']
]);
const legacy = 'nocobase_storage_dir';
const passphrase = config.BACKUP_PASSPHRASE;
const utc = () => new Date().toISOString();
const stamp = utc().replace(/\D/g, '').slice(0,14);
const temporary = mkdtempSync(join(tmpdir(), 'iot-dr-'));

function tar(argv, options) {
  // Windows bsdtar otherwise decodes GNU tar UTF-8 names using the local
  // ANSI codepage, changing filenames even when the file contents match.
  if (process.platform === 'win32') {
    return run(join(process.env.SystemRoot, 'System32', 'tar.exe'),
      ['--options', 'hdrcharset=UTF-8', ...argv], options);
  }
  return run('tar', argv, options);
}

function copyDirectory(from, to) {
  files(from); // Reject links before copying.
  cpSync(from, to, { recursive: true, force: false, errorOnExist: true });
}

// Never extract links or absolute / parent paths. Archives and SQL must still
// come from a trusted source. A file list checksum is not a signature.
function extract(input, dest) {
  const lines = tar(['-tf',input]).split(/\r?\n/);
  const details = tar(['-tvf',input]).split(/\r?\n/);
  if (lines.some(path => !path || /(^[\\/]|:|\\|(^|\/)\.\.(\/|$))/.test(path)) ||
      details.some(line => !/^[-d]/.test(line))) throw Error('Unsupported member in tar archive.');
  mkdirSync(dest);
  tar(['-xf',input,'-C',dest]);
  files(dest);
}

async function backup(pg) {
  pg.requireIdle();
  const base = resolve(args.outputdir || target || join(root, 'backups'));
  for (const rel of [...copies.values(), 'data/nocobase_storage']) {
    if ((base + sep).startsWith(resolve(root, rel) + sep)) throw Error('Choose a backup path outside the source directories.');
  }
  if (config.APP_ENV === 'production' && (!local || !passphrase || passphrase.length < 16))
    throw Error('Production backup requires .env and an independent BACKUP_PASSPHRASE of at least 16 characters.');
  const dir = existsSync(base) ? join(base, 'backup_' + stamp + '_' + id) : base;
  mkdirSync(dirname(dir), { recursive: true });
  mkdirSync(dir, { mode: 0o700 });
  try {
    const name = 'postgres_' + pg.db + '.sql';
    const sql = join(temporary, name);
    pg.dump(sql);
    if (args.compress) {
      await pipeline(createReadStream(sql), createGzip(), createWriteStream(join(dir, name + '.gz'), { mode: 0o600 }));
    } else copyFileSync(sql, join(dir, name));
    if (local) {
      // Never write the passphrase itself, comments, or undocumented values.
      const keys = Object.keys(parseEnv(local)).filter(k => k !== 'BACKUP_PASSPHRASE');
      writeFileSync(join(dir, '.env.redacted'), keys.map(k => k + '=***REDACTED***').join('\n') + '\n');
      const plain = local.replace(/^[ \t]*(?:export\s+)?BACKUP_PASSPHRASE\s*=.*$/gm, '');
      if (passphrase) writeFileSync(join(dir, '.env.enc'), seal(plain, passphrase));
    }
    const sources = [];
    for (const [key, rel] of copies) {
      if (!existsSync(join(root, rel))) continue;
      copyDirectory(join(root, rel), join(dir, key));
      sources.push(key);
    }
    if (pg.docker) {
      const volumes = run('docker', ['volume','ls','--format','{{.Name}}']).split(/\r?\n/);
      if (volumes.includes(pg.volume)) {
        run('docker', ['run','--pull=never','--rm','-v',pg.volume + ':/vol:ro','postgres:16-alpine','tar','-czf','-','-C','/vol','.'],
          {to: join(dir, 'nocobase_storage.tar.gz')});
      }
    } else if (existsSync(join(root,'data/nocobase_storage'))) {
      copyDirectory(join(root,'data/nocobase_storage'), join(dir, legacy));
    }
    for (const name of ['docker-compose.yml','.env.example','db/init/00_roles.sql','db/init/00_roles.sh']) {
      if (existsSync(join(root,name))) copyFileSync(join(root,name),join(dir,basename(name)));
    }
    pg.requireIdle();
    writeFileSync(join(dir,'snapshot_meta.json'), JSON.stringify({
      version:'2.0.2', dbName:pg.db, createdAt:utc(), sources, encryptedEnv:existsSync(join(dir,'.env.enc'))
    },null,2));
    await signFiles(dir);
    if (args.archive) {
      const archive = dir + '.tar.gz';
      tar(['-czf','-','-C',dirname(dir),basename(dir)], {to:archive});
      console.log('ARCHIVE_PATH=' + archive);
    }
    console.log('SNAPSHOT_DIR=' + dir);
  } catch (error) {
    // mkdirSync above was exclusive, so this can only be the new child.
    rmSync(dir, {recursive:true, force:true});
    throw error;
  }
}

function restoreSettings(dir) {
  const encrypted = join(dir,'.env.enc');
  if (args['recover-env'] && (existsSync(envPath) || !existsSync(encrypted))) {
    throw Error('RecoverEnv requires an encrypted backup and a new installation without a .env.');
  }
  if (!existsSync(encrypted)) return;
  const plain = unseal(readFileSync(encrypted), passphrase);
  const source = parseEnv(plain);
  if (args['recover-env']) return plain;
  for (const key of ['DEVICE_KEY_ENC_KEY','NOCOBASE_APP_KEY']) {
    if (source[key] && source[key] !== config[key]) throw Error('Supply the original ' + key + ' before restoring.');
  }
}

function stageAssets(dir, pg, recovery) {
  const changes = [];
  const stage = (to, populate) => {
    mkdirSync(dirname(to), {recursive:true});
    const next = to + '.staged_' + id;
    populate(next);
    changes.push({to, next, previous:to + '.previous_' + id});
  };
  for (const [key, rel] of copies) {
    if (existsSync(join(dir,key))) stage(join(root,rel), dest => copyDirectory(join(dir,key), dest));
  }
  const archive = ['nocobase_storage.tar.gz','nocobase_storage.tar'].map(name => join(dir,name)).find(existsSync);
  let legacyDir = join(dir, legacy);
  if (archive) {
    legacyDir = join(temporary, 'legacy');
    extract(archive, legacyDir);
  }
  if (existsSync(legacyDir)) {
    if (!pg.docker) stage(join(root,'data/nocobase_storage'), dest => copyDirectory(legacyDir, dest));
    else {
      // Use a new volume so that the existing volume remains available for rollback.
      const newVolume = 'iot_platform_restore_' + id;
      const input = archive || join(temporary, 'legacy.tar');
      if (!archive) tar(['-cf','-','-C',legacyDir,'.'], {to:input});
      run('docker', ['volume','create',newVolume]);
      console.log('STAGED_VOLUME=' + newVolume);
      run('docker',['run','--pull=never','--rm','-i','-v',newVolume + ':/vol','postgres:16-alpine','tar',
        input.endsWith('.gz') ? '-xzf' : '-xf','-','-C','/vol'], {from:input});
      recovery = (recovery ?? local).replace(/^[ \t]*(?:export\s+)?NOCOBASE_VOLUME\s*=.*$/gm,'') + '\nNOCOBASE_VOLUME=' + newVolume + '\n';
    }
  }
  if (recovery !== undefined) stage(envPath, dest => writeFileSync(dest, recovery, {mode:0o600, flag:'wx'}));
  return changes;
}

function activate(pg, stage, changes) {
  const previous = pg.db + '_old_' + id;
  const exists = pg.admin("SELECT 1 FROM pg_database WHERE datname='" + pg.db + "';") === '1';
  const undo = [];
  try {
    pg.requireIdle();
    for (const {to,next,previous:old} of changes) {
      if (existsSync(to)) {
        renameSync(to, old);
        undo.push(() => renameSync(old, to));
      }
      renameSync(next, to);
      undo.push(() => renameSync(to, next));
    }
    // PG16 rolls back both renames if either fails.
    const rename = (a,b) => 'ALTER DATABASE "' + a + '" RENAME TO "' + b + '";';
    pg.admin('BEGIN; ' + (exists ? rename(pg.db, previous) : '') + rename(stage, pg.db) + ' COMMIT;');
  } catch (error) {
    for (const revert of undo.reverse()) {
      try { revert(); } catch (e) { console.error('Manual file rollback required:',e.message); }
    }
    throw error;
  }
  if (exists) console.log('PREVIOUS_DATABASE=' + previous);
  console.log('ROLLBACK_SUFFIX=.previous_' + id);
  console.log('Restored ' + pg.db + '. Sessions cleared. Pending commands require reconciliation. Services remain stopped.');
}

async function restore(input) {
  let dir = resolve(input);
  if (statSync(dir).isFile()) {
    const dest = join(temporary, 'extracted');
    extract(dir,dest);
    const contents = readdirSync(dest);
    dir = contents.length === 1 ? join(dest, contents[0]) : dest;
  }
  await verifyFiles(dir);
  const recovery = restoreSettings(dir);
  const pg = connect(args, recovery === undefined ? config : { ...parseEnv(recovery), ...process.env });
  if (!args['verify-only']) pg.requireIdle();
  const metaPath = join(dir, 'snapshot_meta.json');
  const source = existsSync(metaPath) ? JSON.parse(readFileSync(metaPath,'utf8')).dbName : pg.db;
  if (!/^[a-zA-Z_][a-zA-Z_0-9]*$/.test(source)) throw Error('Invalid source database name.');
  let dump = join(dir, 'postgres_' + source + '.sql');
  if (existsSync(dump + '.gz')) {
    const tempSql = join(temporary, 'restore.sql');
    await pipeline(createReadStream(dump + '.gz'), createGunzip(), createWriteStream(tempSql,{mode:0o600,flag:'wx'}));
    dump = tempSql;
  }
  if (statSync(dump).size < 64) throw Error('Empty SQL dump.');
  const stage = pg.db + '_stage_' + id;
  pg.admin('CREATE DATABASE "' + stage + '" TEMPLATE template0 ENCODING \'UTF8\';');
  let switched = false, createdRoles = [];
  try {
    createdRoles = pg.hydrate(stage, dump);
    console.log('Staging database validated.');
    if (args['verify-only']) return;
    const changes = stageAssets(dir,pg,recovery);
    activate(pg,stage,changes);
    switched = true;
  } catch (error) {
    createdRoles = error.createdRoles || createdRoles;
    throw error;
  } finally {
    if (!switched) {
      pg.admin('DROP DATABASE "' + stage + '";');
      for (const role of createdRoles) pg.admin('DROP ROLE ' + role + ';');
    }
  }
}

try {
  if (extra.length) throw Error('Unexpected argument.');
  if (action === 'backup') await backup(connect(args,config));
  else if (action === 'restore' && target) await restore(target);
  else throw Error('Usage: snapshot.mjs backup [directory] | restore <directory or archive>');
} catch (error) {
  console.error('[snapshot]',error.message);
  process.exitCode = 1;
} finally {
  rmSync(temporary,{recursive:true, force:true});
}
