// Smoke test for a freshly provisioned v2.0.2 Compose project only.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { request } from 'node:https';
import { parseEnv } from 'node:util';
import { setTimeout as sleep } from 'node:timers/promises';

const env = parseEnv(readFileSync('.env','utf8'));
const legacy = process.argv.includes('--legacy');
const inside = (service, ...args) => execFileSync('docker',['compose','exec','-T',service,...args],{ encoding:'utf8' });
const ca = inside('web-proxy', 'cat', '/etc/nginx/certs/fullchain.pem');
function call(path, { body, cookie } = {}) {
  return new Promise((resolve,reject) => {
    const req = request({ host:'127.0.0.1', port:env.WEB_HTTPS_PORT || 8443, path, ca,
      method:body ? 'POST' : 'GET', headers:{ 'Content-Type':'application/json', Cookie:cookie || '' } }, res => {
      let data = '';
      res.setEncoding('utf8');
      res.on('data',s => {data+=s;});
      res.on('end',() => resolve({ status:res.statusCode, headers:res.headers, data }));
    });
    req.on('error',reject);
    req.setTimeout(10000,() => req.destroy(Error('Gateway smoke test timed out.')));
    req.end(body ? JSON.stringify(body) : undefined);
  });
}

assert.equal((await call('/healthz')).status, 200);
assert.equal((await call('/')).status, 200);
for (let n=0; n<18; n++) {
  const health = JSON.parse((await call('/api/v1/health')).data);
  if (health.dbConnected && health.authStoreReady && health.capabilities.nocobaseEnabled === legacy) break;
  assert.ok(n < 17, 'Expected database, authentication and NocoBase status not reached.');
  await sleep(1000);
}
const login = await call('/api/v1/auth/login', { body:{account:'admin', password:env.BOOTSTRAP_ADMIN_PASSWORD} });
assert.equal(login.status,200);
const tokenCookie = login.headers['set-cookie'][0];
if (env.APP_ENV === 'production') assert.ok(/;\s*Secure/i.test(tokenCookie));
const cookie = tokenCookie.split(';')[0];
assert.ok([401,403].includes((await call('/nocobase/')).status));
const result = await call('/nocobase/',{cookie});
if (legacy) assert.ok(result.status >= 200 && result.status < 400);
else assert.equal(result.status,503);
assert.equal((await call('/api/v1/auth/logout',{cookie,body:{}})).status,200);
const acl = inside('postgres-db','psql','-XqAt','-U',env.POSTGRES_SUPERUSER,'-d',env.POSTGRES_DB,'-c',`
  SELECT has_table_privilege('nocobase_user','public.telemetry_records','SELECT'),
    has_table_privilege('nocobase_user','public.telemetry_records','INSERT,UPDATE,DELETE,TRUNCATE'),
    has_function_privilege('nocobase_user','public.nocode_create_business_table(text,text,jsonb)','EXECUTE');`);
assert.equal(acl.trim(),'t|f|f');
console.log('HTTPS, portal, gateway login, legacy route and business ACL checks passed, legacy=' + legacy);
