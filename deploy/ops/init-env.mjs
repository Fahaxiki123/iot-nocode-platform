// Generate a fresh local installation. Do not log, reuse or overwrite credentials.
import { randomBytes } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';

const example = readFileSync(new URL('../../.env.example', import.meta.url), 'utf8');
const filled = example.replace(/^(\w+_(?:PASSWORD|SECRET|KEY))=\r?$/gm,
  (_, name) => name + '=' + randomBytes(32).toString('base64url'));
writeFileSync(new URL('../../.env', import.meta.url), filled, { flag: 'wx', mode: 0o600 });
console.log('已生成 .env。请妥善保存，通过 BOOTSTRAP_ADMIN_PASSWORD 查看首个管理员密码。');
