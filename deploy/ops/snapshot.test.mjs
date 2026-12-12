import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { seal, unseal, signFiles, verifyFiles } from './snapshot-files.mjs';

test('configuration encryption authenticates passphrase and content', () => {
  const text = 'NAME=备份\nPASSWORD=sample value!\n', pass = 'test-only';
  const encrypted = seal(text,pass);
  assert.equal(encrypted.includes('PASSWORD='),false);
  assert.notDeepEqual(encrypted,seal(text,pass));
  assert.equal(unseal(encrypted,pass),text);
  assert.throws(() => unseal(encrypted,'wrong'));
  encrypted[encrypted.length-1] ^= 1;
  assert.throws(() => unseal(encrypted,pass));
});

test('manifest protects hidden files, changed content and unexpected extra files', async () => {
  const temp = mkdtempSync(join(tmpdir(),'iot-manifest-'));
  try {
    const secret = join(temp,'.env.enc');
    writeFileSync(secret,'fixture 1');
    writeFileSync(join(temp,'附件.txt'),'fixture 2');
    await signFiles(temp);
    await verifyFiles(temp);
    writeFileSync(secret,'other');
    await assert.rejects(verifyFiles(temp),/mismatch/);
    writeFileSync(secret,'fixture 1');
    writeFileSync(join(temp,'extra.sql'),'fixture 3');
    await assert.rejects(verifyFiles(temp),/mismatch/);
  } finally {
    rmSync(temp,{recursive:true,force:true});
  }
});
