import assert from 'node:assert/strict';
import { access, readFile } from 'node:fs/promises';
import test from 'node:test';

const readProjectFile = (path) => readFile(new URL(`../${path}`, import.meta.url), 'utf8');
const monacoModules = [
  'monaco-editor/editor/editor.api.js',
  'monaco-editor/features/register.all.js',
  'monaco-editor/languages/definitions/ini/register.js',
  'monaco-editor/languages/definitions/javascript/register.js',
  'monaco-editor/languages/definitions/yaml/register.js',
  'monaco-editor/languages/features/typescript/register.js',
  'monaco-editor/editor/editor.worker.js',
  'monaco-editor/languages/features/typescript/ts.worker.js'
];

test('editor pages use the bundled lazy Monaco configuration', async () => {
  const [templatesView, scriptsView, editor, monacoConfig, viteConfig] = await Promise.all([
    readProjectFile('src/views/templates/index.jsx'),
    readProjectFile('src/views/scripts/index.jsx'),
    readProjectFile('src/components/CodeEditor/index.jsx'),
    readProjectFile('src/components/CodeEditor/LocalEditor.jsx'),
    readProjectFile('vite.config.mjs')
  ]);

  assert.match(templatesView, /from 'components\/CodeEditor'/);
  assert.match(scriptsView, /from 'components\/CodeEditor'/);
  assert.doesNotMatch(templatesView, /from '@monaco-editor\/react'/);
  assert.doesNotMatch(scriptsView, /from '@monaco-editor\/react'/);
  assert.match(editor, /lazy\(\(\) => import\('.\/LocalEditor'\)\)/);

  assert.match(monacoConfig, /from 'monaco-editor\/editor\/editor\.api\.js'/);
  assert.match(monacoConfig, /editor\.worker\.js\?worker/);
  assert.match(monacoConfig, /ts\.worker\.js\?worker/);
  assert.match(monacoConfig, /loader\.config\(\{ monaco \}\)/);
  assert.doesNotMatch(monacoConfig, /monaco-editor\/esm\/vs\//);
  assert.doesNotMatch(monacoConfig, /cdn\.jsdelivr\.net/);

  for (const chunk of ['**/LocalEditor-*', '**/ts.worker-*', '**/tsMode-*', '**/yaml.worker-*']) {
    assert.ok(viteConfig.includes(`'${chunk}'`), `editor chunk must load on demand: ${chunk}`);
  }
});

test('bundled Monaco modules resolve through package exports', async () => {
  await Promise.all(
    monacoModules.map(async (moduleName) => {
      const resolvedModule = import.meta.resolve(moduleName);
      await access(new URL(resolvedModule));
    })
  );
});
