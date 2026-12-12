import { readFile } from 'node:fs/promises';
import assert from 'node:assert/strict';
import { parse, compileScript } from 'vue/compiler-sfc';
import { createSSRApp } from 'vue';
import { renderToString } from 'vue/server-renderer';

// Compile the actual Vue SFCs entirely in memory. This does not run a development server.
const modules = new Map();
async function componentURL(file, inlineTemplate = true) {
  const key = file.href + (inlineTemplate ? '#render' : '#setup');
  if (modules.has(key)) return modules.get(key);
  const source = await readFile(file, 'utf8');
  const { descriptor, errors } = parse(source, { filename: file.pathname });
  assert.deepEqual(errors, []);
  let code = compileScript(descriptor, { id: 'test', inlineTemplate }).content;
  for (const match of [...code.matchAll(/from ['"]([^'"]+)['"]/g)]) {
    const target = match[1];
    const url = target.endsWith('.vue') ? await componentURL(new URL(target, file))
      : target.startsWith('.') ? new URL(target, file).href : import.meta.resolve(target);
    code = code.replace(match[0], () => 'from "' + url + '"');
  }
  const uri = 'data:text/javascript;base64,' + Buffer.from(code).toString('base64');
  modules.set(key, uri);
  return uri;
}
export async function render(name, props) {
  const uri = await componentURL(new URL('../src/components/' + name + '.vue', import.meta.url));
  const { default: component } = await import(uri);
  return renderToString(createSSRApp(component, props));
}

export async function getScript(name) {
  const uri = await componentURL(new URL('../src/components/' + name + '.vue', import.meta.url), false);
  return (await import(uri)).default;
}

export async function editor(name) {
  const page = await getScript(name);
  let state;
  await renderToString(createSSRApp({ setup() {
    state = page.setup({}, { expose() {} });
    return () => null;
  } }));
  return state;
}
