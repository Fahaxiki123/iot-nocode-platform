import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { fileURLToPath } from 'node:url';

const run = promisify(execFile);
const suites = ['test_4_scenarios.mjs', 'test_v201_acceptance.mjs', 'bench_200_terminals.mjs'];

for (const suite of suites) {
  test(suite + ' fails closed when Go or PostgreSQL is unavailable', async t => {
    let health = { service: 'iot-platform-local-all-in-one', ok: true };
    const requests = [];
    const server = createServer((req, res) => {
      requests.push(req.url);
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(health));
    });
    await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
    t.after(() => { if (server.listening) server.close(); });
    const env = { ...process.env, HTTP_PORT: String(server.address().port), TEST_HOST: '127.0.0.1', FORCE_STANDALONE: '' };
    const check = async () => {
      await assert.rejects(run(process.execPath, [fileURLToPath(new URL(suite, import.meta.url))], {
        env, timeout: 12000,
      }), err => {
        assert.equal(err.code, 1);
        assert.match(err.stderr, /未启动模拟服务/);
        assert.doesNotMatch(err.stdout, /STANDALONE|PASS/);
        return true;
      });
    };
    await check();
    health = { service: 'iot-gateway', ok: true, authStoreReady: true, pgConfigured: true, dbConnected: false };
    await check();
    await new Promise(resolve => server.close(resolve));
    await check();
    assert.deepEqual(requests, ['/api/v1/health', '/api/v1/health']);
  });
}
