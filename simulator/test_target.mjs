/**
 * These suites write test fixtures. Run only against a disposable test database
 * bootstrapped with db/init and db/seeds/demo_water_legacy.sql. No field devices.
 * Default target: Go gateway (HTTP_PORT, default 8090) and its configured TCP/UDP
 * ingress. The legacy Node simulator is available only via --standalone.
 */
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

function parsePort(value) {
  const port = Number(value);
  assert.ok(Number.isInteger(port) && port > 0 && port <= 65535, '测试端口配置无效');
  return port;
}

export async function openTestTarget(terminalCount) {
  if (process.argv.includes('--standalone')) {
    const { startAllInOneServer } = await import('./local_all_in_one_dev.mjs');
    const host = '127.0.0.1';
    const walFilePath = join(tmpdir(), 'iot-standalone-' + randomUUID() + '.jsonl');
    const walQuarantinePath = walFilePath + '.quarantine';
    const server = await startAllInOneServer({
      walFilePath, walQuarantinePath, enableBackgroundSim: false,
      bindHost: host, httpPort: 0, tcpPort: 0, udpPort: 0,
      terminalCount, frameAssemblyTimeoutMs: 400, quiet: true,
    });
    const managedServer = {
      async close() {
        await server.close();
        await Promise.all([walFilePath, walQuarantinePath].map(path => rm(path, { force: true })));
      },
    };
    const { http: httpPort, tcp: tcpPort, udp: udpPort } = server.ports;
    const baseUrl = `http://${host}:${httpPort}`;
    const targetLabel = 'STANDALONE · Node 模拟服务，不能作为 Go、PostgreSQL 或真机验收结果';
    console.log(`[测试目标] ${targetLabel} · ${baseUrl}`);
    return { managedServer, host, httpPort, tcpPort, udpPort, baseUrl, targetLabel };
  }

  assert.notEqual(process.env.FORCE_STANDALONE, '1', '旧环境变量已停用，请移除后显式使用 --standalone。');
  const host = process.env.TEST_HOST || '127.0.0.1';
  const httpPort = parsePort(process.env.HTTP_PORT || 8090);
  const baseUrl = `http://${host}:${httpPort}`;
  try {
    const get = path => fetch(baseUrl + path, { redirect: 'error', signal: AbortSignal.timeout(3000) });
    const response = await get('/api/v1/health');
    assert.ok(response.ok, `网关健康检查返回 HTTP ${response.status}`);
    const health = await response.json();
    assert.equal(health.service, 'iot-gateway', '目标必须是 Go 网关');
    assert.ok(health.ok && health.pgConfigured && health.dbConnected, 'PostgreSQL 未配置或尚未连接');
    assert.ok(health.authStoreReady && health.capabilities?.templatesReady, '用户或模板配置尚未加载');
    assert.equal((await get('/api/v1/auth/me')).status, 401, '网关会话检查不符合预期');
    const tcpPort = parsePort(process.env.TCP_PORT || health.tcpIngress?.split(':').at(-1));
    const udpPort = parsePort(process.env.UDP_PORT || health.udpIngress?.split(':').at(-1));
    const targetLabel = `Go ${health.version} + PostgreSQL · 模拟终端，未验真机`;
    console.log(`[测试目标] ${targetLabel} · ${baseUrl} · TCP ${tcpPort} · UDP ${udpPort}`);
    return { managedServer: null, host, httpPort, tcpPort, udpPort, baseUrl, targetLabel };
  } catch (err) {
    throw new Error(`无法使用 ${baseUrl} 的 Go + PostgreSQL 测试环境。未启动模拟服务。仅本机模拟请显式传 --standalone。`, { cause: err });
  }
}

async function fixtureRequest(baseUrl, token, path, body) {
  const response = await fetch(baseUrl + path, {
    method: body ? 'POST' : 'GET', headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
    signal: AbortSignal.timeout(5000), redirect: 'error', body: body && JSON.stringify(body),
  });
  if (!response.ok) throw new Error(`测试数据准备失败 ${path} · HTTP ${response.status} · ${await response.text()}`);
  return response.json();
}

// v2.0.2 keeps unclaimed devices outside normal ingestion. Register the
// synthetic fixture addresses explicitly instead of relying on auto-claim.
export async function prepareTelemetryFixtures(baseUrl, token, addresses) {
  const { sites } = await fixtureRequest(baseUrl, token, '/api/v1/ledgers/sites');
  const site = sites.find(s => s.siteGroup === 'SITE_GROUP_A');
  assert.ok(site, '缺少 SITE_GROUP_A 测试站点，请在空白测试库中导入 db/seeds/demo_water_legacy.sql');
  const { terminals } = await fixtureRequest(baseUrl, token, '/api/v1/ledgers/terminals');
  const occupied = new Set(terminals.map(t => t.deviceAddr.toUpperCase()));
  const devices = addresses.map(n => '0x' + n.toString(16).toUpperCase().padStart(4, '0'));
  for (const deviceAddr of devices) {
    assert.ok(!occupied.has(deviceAddr.toUpperCase()), `${deviceAddr} 已登记。为避免改写既有设备，请使用新的隔离测试库。`);
  }
  for (const deviceAddr of devices) {
    await fixtureRequest(baseUrl, token, '/api/v1/ledgers/terminals', {
      deviceAddr, name: `E2E ${deviceAddr}`, siteId: site.id,
      templateId: 'tpl-14n-default', protocolVersion: '14+4N',
    });
  }
}

// Only use an explicit fixture binding. Never select another command by index
// or protocol version, and never pick a new revision during a retry.
export async function commandFactory(baseUrl, token, managedServer) {
  if (managedServer) return () => ({});
  const { templates } = await fixtureRequest(baseUrl, token, '/api/v1/protocols');
  return (templateId, cmdHex) => {
    const tpl = templates.find(t => t.id === templateId && t.isActive);
    assert.ok(tpl?.revision > 0, `缺少已启用的测试模板或版本号 · ${templateId}`);
    return { commandUid: randomUUID(), templateId, templateRevision: tpl.revision, cmdHex };
  };
}
