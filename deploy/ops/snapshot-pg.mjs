import { spawnSync } from 'node:child_process';
import { closeSync, openSync } from 'node:fs';

const roles = {
  iot_app: 'IOT_APP_DB_PASSWORD',
  iot_ingestor: 'IOT_INGESTOR_DB_PASSWORD',
  iot_migrator: 'IOT_MIGRATOR_DB_PASSWORD',
  nocobase_user: 'NOCOBASE_DB_PASSWORD'
};

// Streams SQL and archives directly via file descriptors. No shell interpolation,
// text conversion in PowerShell or database passwords on process command lines.
export function run(program, args, { input, from, to, env = process.env, silent = false } = {}) {
  const stdin = from ? openSync(from, 'r') : 'pipe';
  let stdout = 'pipe';
  try {
    if (to) stdout = openSync(to, 'wx', 0o600);
    const result = spawnSync(program, args, {
      input, stdio: [stdin, stdout, silent ? 'ignore' : 'inherit'],
      windowsHide: true, maxBuffer: 32 * 1024 * 1024, env
    });
    if (result.error) throw result.error;
    if (result.status !== 0) throw Error(program + ' failed. Exit ' + result.status);
    return result.stdout?.toString('utf8').trim();
  } finally {
    if (from) closeSync(stdin);
    if (to && typeof stdout === 'number') closeSync(stdout);
  }
}

export function connect(options, config) {
  const container = options.pgcontainer || config.PG_CONTAINER || 'iot-postgres-db';
  const volume = options.nocobasevolume || config.NOCOBASE_VOLUME || 'iot_platform_nocobase_storage';
  const db = options.dbname || config.POSTGRES_DB || 'iot_platform';
  const user = options.dbuser || config.POSTGRES_SUPERUSER || config.POSTGRES_USER || 'postgres';
  const host = options.pghost || config.PGHOST || '127.0.0.1';
  const port = options.pgport || config.PGPORT || '15432';
  const mode = (options.mode || config.BACKUP_MODE || 'auto').toLowerCase();
  if (!/^[a-zA-Z_][a-zA-Z_0-9]{0,42}$/.test(db) || /^(postgres|template[01])$/i.test(db))
    throw Error('Choose a non-system platform database with a simple identifier (maximum 43 characters).');
  if (![container,volume].every(x => /^[a-zA-Z0-9][a-zA-Z_0-9.-]*$/.test(x))) throw Error('Invalid Docker name.');
  if (!['docker','native','auto'].includes(mode)) throw Error('Expected Auto, Native or Docker mode.');
  let active = [];
  if (mode !== 'native') {
    try { active = run('docker', ['ps','--format','{{.Names}}'], { silent: true }).split(/\r?\n/); }
    catch (err) { if (mode === 'docker') throw err; }
  }
  const docker = active.includes(container);
  if (mode === 'docker' && !docker) throw Error('PostgreSQL container is stopped.');
  const pgEnv = { ...process.env, PGCLIENTENCODING:'UTF8', PGCONNECT_TIMEOUT:'8' };
  if (!pgEnv.PGPASSWORD && config.POSTGRES_SUPERUSER_PASSWORD) pgEnv.PGPASSWORD = config.POSTGRES_SUPERUSER_PASSWORD;
  function pg(program, database, args, io = {}, role = user, env = io.env || pgEnv) {
    const cli = ['-w', '-U', role, '-d', database, ...args];
    if (!docker) return run(program, ['-h', host, '-p', port, ...cli], { ...io, env });
    const passEnv = ['PGCLIENTENCODING', 'PGPASSWORD', 'PGCONNECT_TIMEOUT', ...Object.values(roles)]
      .filter(k => env[k]).flatMap(k => ['-e', k]);
    return run('docker', ['exec','-i', ...passEnv, container, program, '-h', '127.0.0.1', ...cli], { ...io, env });
  }
  const sql = (database, statement, io = {}) => pg('psql', database, ['-XqAt','-v','ON_ERROR_STOP=1'], { input: statement + '\n', ...io });
  const admin = statement => sql('postgres', statement);
  function requireIdle() {
    if (docker && active.some(c => ['iot-gateway','iot-nocobase-app','iot-web-proxy'].includes(c)))
      throw Error('Stop the application containers for a consistent snapshot and retain postgres-db.');
    if (admin("SELECT COUNT(*) FROM pg_stat_activity WHERE backend_type='client backend' AND datname='" + db + "';") !== '0')
      throw Error('Database has open connections. Stop writers before taking or restoring a snapshot.');
  }

  function hydrate(stage, file) {
    // Roles are cluster-scoped. Never change an existing role, even on failure.
    // New roles get supplied strong passwords, never historical demo credentials.
    const created = [];
    try {
      for (const [role, key] of Object.entries(roles)) {
        const exists = admin("SELECT rolcanlogin AND NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb) FROM pg_roles WHERE rolname='" + role + "';");
        if (exists === 'f') throw Error('Incompatible existing PostgreSQL role: ' + role);
        const password = config[key];
        if (!exists || config.APP_ENV === 'production') {
          if (!password || password.length < 16 || ['iot_migrator_2026','iot_ingestor_2026','iot_app_2026','nocobase_2026'].includes(password))
            throw Error('Missing or weak role password in ' + key + '.');
        }
        if (!exists) {
          sql(stage, '\\getenv pwd ' + key + "\nCREATE ROLE " + role + " LOGIN PASSWORD :'pwd' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;",
            { env: { ...pgEnv, [key]: password } });
          created.push(role);
        }
        if (password) pg('psql', stage, ['-XqAt','-c','SELECT 1'], {}, role, { ...pgEnv, PGPASSWORD: password });
      }
      pg('psql', stage, ['-Xq','-v','ON_ERROR_STOP=1'], { from: file });
      if (sql(stage, "SELECT schema_version FROM public.iot_schema_meta WHERE id=1 AND init_complete;") !== '2.0.2')
        throw Error('An initialized v2.0.2 database is required. Migrate older snapshots separately before switching.');
      sql(stage, "BEGIN; DELETE FROM public.iot_sessions; UPDATE public.command_logs SET receipt_status='session_disconnected', receipt_label='恢复后结果未知，请核对' WHERE receipt_status='pending'; COMMIT;");
      if (sql(stage, "SELECT COUNT(*) FROM public.iot_sessions;") !== '0') throw Error('Session reset failed.');
      return created;
    } catch (error) {
      error.createdRoles = created;
      throw error;
    }
  }
  return {
    db, docker, volume, requireIdle, admin, hydrate,
    dump(to) {
      if (sql(db, "SELECT schema_version FROM public.iot_schema_meta WHERE id=1 AND init_complete;") !== '2.0.2')
        throw Error('Backup requires a fully initialized v2.0.2 database.');
      pg('pg_dump', db, ['--encoding=UTF8'], { to });
    }
  };
}
