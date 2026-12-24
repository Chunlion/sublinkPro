import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';

test('template stream login redirect respects the configured base path', async () => {
  const source = await readFile(new URL('../src/api/templates.js', import.meta.url), 'utf8');

  assert.match(source, /__SUBLINK_CONFIG__\?\.basePath/);
  assert.doesNotMatch(source, /window\.location\.href = ['"]\/login['"]/);
});

test('share list ignores stale request results', async () => {
  const source = await readFile(new URL('../src/views/subscriptions/component/ShareManageDialog.jsx', import.meta.url), 'utf8');

  assert.match(source, /const requestId = \+\+listRequestIdRef\.current/);
  assert.match(source, /requestId !== listRequestIdRef\.current/);
});

test('node import preserves hopping port lists while splitting multiple links', async () => {
  const source = await readFile(new URL('../src/views/nodes/index.jsx', import.meta.url), 'utf8');
  const block = source.match(/let nodeLinks;([\s\S]*?)if \(nodeLinks.length === 0\)/);
  assert.ok(block);
  const splitLinks = new Function('nodeForm', 'isWireGuardConfig', 'isClashYamlConfig', `let nodeLinks;${block[1]}return nodeLinks;`);
  const native = 'hysteria2://password@example.com:24443-24543,25000/?alpn=h3,h2#native';
  const legacy = 'hy2://password@[2001:db8::1]:24443/?mport=24443-24543,25000#legacy';
  const other = 'trojan://password@example.com:443#other';

  for (const separator of ['\n', '\r\n', ',', ', ']) {
    assert.deepEqual(splitLinks({ link: `${native}${separator}${legacy}${separator}${other}` }, false, false), [native, legacy, other]);
  }
  assert.deepEqual(splitLinks({ link: `  ${native}  ` }, false, false), [native]);
  const yaml = 'proxies:\n  - name: node\n    ports: 24443-24543,25000';
  assert.deepEqual(splitLinks({ link: yaml }, false, true), [yaml]);
});


test('single and batch dialer controls preserve paginated node search and newer results', async () => {
  const [single, batch, dialer, nodes] = await Promise.all(
    ['NodeDialog.jsx', 'BatchDialerProxyDialog.jsx', 'NodeDialerFields.jsx', '../index.jsx'].map((name) =>
      readFile(new URL(`../src/views/nodes/component/${name}`, import.meta.url), 'utf8')
    )
  );
  assert.match(single, /onSearch=\{onFetchProxyNodes\}/);
  assert.match(batch, /onSearch=\{onFetchProxyNodes\}/);
  assert.match(dialer, /onSearch=\{onSearch\}/);
  assert.match(single, /nameMode: name\.trim\(\) \? 'remark' : nodeForm\.nameMode/);
  assert.match(nodes, /id: currentNode\.ID \?\? currentNode\.Id \?\? currentNode\.id/);

  const block = nodes.match(/const fetchProxyNodes = useCallback\(async \(search = ''\) => \{([\s\S]*?)\n  \}, \[\]\);/);
  assert.ok(block);
  const pending = [];
  const getNodes = (query) => new Promise((resolve) => pending.push({ query, resolve }));
  const ref = { current: { query: null, requestId: 0 } };
  let options, loading;
  const fetchNodes = new Function('getNodes', 'proxyNodeSearchRef', 'setProxyNodeOptions', 'setLoadingProxyNodes',
    `return async (search = '') => {${block[1]}}`)(getNodes, ref, (next) => { options = next; }, (next) => { loading = next; });
  const first = fetchNodes();
  await fetchNodes();
  assert.equal(pending.length, 1, 'focus and initial search share one request');
  assert.deepEqual(pending[0].query, { page: 1, pageSize: 200, search: '' });
  pending[0].resolve({ data: { items: ['initial'] } });
  await first;
  const older = fetchNodes('old');
  const newer = fetchNodes('new');
  pending[2].resolve({ data: { items: ['new'] } });
  await newer;
  pending[1].resolve({ data: { items: ['old'] } });
  await older;
  assert.deepEqual(options, ['new']);
  assert.equal(loading, false);
  const cleared = fetchNodes('');
  assert.equal(pending[3].query.search, '', 'clearing search reloads the default page');
  pending[3].resolve({ data: { items: ['initial'] } });
  await cleared;
  assert.deepEqual(options, ['initial']);
});
