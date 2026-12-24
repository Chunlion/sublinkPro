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
  assert.match(source, /const nodeLinks = splitNodeImportText\(nodeForm\.link\)/);
  const { splitNodeImportText } = await import('../src/utils/nodeImport.js');
  const native = 'hysteria2://password@example.com:24443-24543,25000/?alpn=h3,h2#native';
  const legacy = 'hy2://password@[2001:db8::1]:24443/?mport=24443-24543,25000#legacy';
  const other = 'trojan://password@example.com:443#other';

  for (const separator of ['\n', '\r\n', ',', ', ']) {
    assert.deepEqual(splitNodeImportText(`${native}${separator}${legacy}${separator}${other}`), [native, legacy, other]);
  }
  assert.deepEqual(splitNodeImportText(`  ${native}  `), [native]);
  const yaml = 'proxies:\n  - name: node\n    ports: 24443-24543,25000';
  assert.deepEqual(splitNodeImportText(yaml), [yaml]);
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


test('NaiveProxy node import, presentation, filter and notices use the same registered protocol', async () => {
  const { getProtocolOptions, getRegisteredProtocolNames, getProtocolNoticeKeys, resolveProtocolPresentationFromLink, buildFieldMetaMap, getFieldGroupKey } =
    await import('../src/utils/protocolPresentation.js');
  const meta = [{ name: 'naive', label: 'NaiveProxy', color: '#5d4037', icon: 'N', fields: [
    { name: 'Protocol', type: 'string', group: 'transport', options: ['https', 'http', 'quic'] },
    { name: 'Password', type: 'string', group: 'auth', secret: true }
  ] }];
  const https = 'naive+https://user:pass@proxy.example.invalid:443#Name';
  const quic = 'naive+quic://user:pass@proxy.example.invalid:443#QUIC';
  const plaintext = 'naive+http://user:pass@proxy.example.invalid:80#Plain';
  const ordinary = 'https://user:pass@proxy.example.invalid:443#HTTPS';
  for (const link of [https, quic, plaintext]) {
    assert.equal(resolveProtocolPresentationFromLink(link, meta).value, 'naive');
    assert.equal(resolveProtocolPresentationFromLink(link).label, 'NaiveProxy');
  }
  assert.equal(resolveProtocolPresentationFromLink(ordinary, meta).value, 'https');
  for (const unsupported of ['naive://proxy.example.invalid', 'naiveproxy://proxy.example.invalid']) {
    assert.equal(resolveProtocolPresentationFromLink(unsupported, meta).value, '');
  }
  assert.deepEqual(getRegisteredProtocolNames(meta), ['naive']);
  assert.equal(getProtocolOptions(getRegisteredProtocolNames(meta), meta)[0].label, 'NaiveProxy');
  const fieldMeta = buildFieldMetaMap(meta[0].fields);
  assert.equal(getFieldGroupKey('Protocol', fieldMeta.Protocol), 'transport');
  assert.equal(fieldMeta.Password.secret, true);

  const compatibility = 'nodes.protocolNotices.naiveCompatibility';
  const unencrypted = 'nodes.protocolNotices.plaintext';
  assert.deepEqual(getProtocolNoticeKeys(`${https}\n${quic}\n${ordinary}`, meta), [compatibility]);
  assert.deepEqual(getProtocolNoticeKeys(`${https},${plaintext}`, meta), [compatibility, unencrypted]);
  assert.deepEqual(getProtocolNoticeKeys(ordinary, meta), []);
  // The actual raw editor sends edited fields: a switch to HTTP updates its warning
  // before save and a switch back to HTTPS does not leave a stale HTTP warning.
  assert.deepEqual(getProtocolNoticeKeys(https, meta, { Protocol: 'http' }), [compatibility, unencrypted]);
  assert.deepEqual(getProtocolNoticeKeys(plaintext, meta, { Protocol: 'https' }), [compatibility]);

  const [dialog, raw, detail, source] = await Promise.all([
    'component/NodeDialog.jsx', 'component/NodeRawInfoEditor.jsx', 'component/NodeDetailsPanel.jsx', 'index.jsx'
  ].map((file) => readFile(new URL(`../src/views/nodes/${file}`, import.meta.url), 'utf8')));
  assert.match(dialog, /getProtocolNoticeKeys\(nodeForm\.link\)/);
  assert.match(raw, /getProtocolNoticeKeys\(node\.Link, protocolMeta, editedFields\)/);
  assert.match(raw, /updateNodeRawInfo\(node\.ID, fields\)/);
  assert.match(detail, /getProtocolNoticeKeys\(node\.Link, protocolMeta\)/);
  assert.match(source, /const nodeLinks = splitNodeImportText\(nodeForm\.link\)/);
  const { splitNodeImportText } = await import('../src/utils/nodeImport.js');
  assert.deepEqual(splitNodeImportText(`${https},${quic}\n${ordinary}`), [https, quic, ordinary]);
  const json = JSON.stringify({ type: 'naive', tag: 'HTTPS', server: 'proxy.example.invalid', server_port: 443, username: 'user', password: 'pass' }, null, 2);
  const outbounds = JSON.stringify({ outbounds: [JSON.parse(json)] }, null, 2);
  const nativeArray = JSON.stringify([{ type: 'naive', name: 'HTTPS', server: 'proxy.example.invalid', port: 443, username: 'user', password: 'pass', protocol: 'https' }], null, 2);
  const singBoxArray = JSON.stringify([JSON.parse(json)], null, 2);
  const nativeWrapper = JSON.stringify({ proxies: JSON.parse(nativeArray) }, null, 2);
  const naiveCLI = JSON.stringify({ listen: 'socks://127.0.0.1:1080', proxy: 'https://user:pass@proxy.example.invalid:443' }, null, 2);
  const naiveCLIArray = JSON.stringify({ listen: ['socks://127.0.0.1:1080'], proxy: ['quic://user:pass@proxy.example.invalid:443'] }, null, 2);
  const configurations = [json, outbounds, nativeArray, singBoxArray, nativeWrapper, naiveCLI, naiveCLIArray];
  for (const config of configurations) assert.deepEqual(splitNodeImportText(config), [config]);

  // Execute the Add Node page's submit handler with a mock backend. Each complete
  // structured configuration must reach addNodes once, not as individual lines.
  const handler = source.match(/const handleSubmitNode = async \(\) => \{([\s\S]*?)\n  \};/);
  assert.ok(handler);
  for (const config of [...configurations, https]) {
    const requests = [];
    const messages = [];
    const form = { link: config, group: 'test', tags: [] };
    const submit = new Function(
      'nodeForm', 'splitNodeImportText', 'showMessage', 't', 'isEditNode', 'addNodes', 'setNodeDialogOpen', 'handleRefresh',
      `return async () => {${handler[1]}}`
    )(form, splitNodeImportText, (message) => messages.push(message), (key) => key, false, async (payload) => {
      requests.push(payload);
      return { data: {} };
    }, () => {}, () => {});
    await submit();
    assert.deepEqual(requests.map(({ link }) => link), [config]);
    assert.deepEqual(messages, ['nodes.page.messages.addSuccess']);
  }

  for (const locale of ['zh-CN', 'en-US']) {
    const translations = JSON.parse(await readFile(new URL(`../src/i18n/locales/${locale}.json`, import.meta.url), 'utf8'));
    assert.match(translations.nodes.protocolNotices.naiveCompatibility, /1\.19\.36/);
    assert.ok(translations.nodes.protocolNotices.plaintext);
  }
});
