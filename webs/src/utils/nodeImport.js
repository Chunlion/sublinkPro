// Keep structured configuration intact; separate a list only at link boundaries.
export function splitNodeImportText(text) {
  const trimmed = text.trim();
  if (!trimmed) return [];
  if ((trimmed.includes('[Interface]') && trimmed.includes('[Peer]')) || trimmed.includes('proxies:')) return [trimmed];
  if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
    try {
      const config = JSON.parse(trimmed);
      if (
        Array.isArray(config) ||
        typeof config.type === 'string' ||
        Array.isArray(config.outbounds) ||
        Array.isArray(config.proxies) ||
        (Object.hasOwn(config, 'listen') && Object.hasOwn(config, 'proxy'))
      )
        return [trimmed];
    } catch {
      // The API is responsible for validation.
    }
  }
  return trimmed
    .split(/[\r\n]+|,\s*(?=[a-z][a-z0-9+.-]*:\/\/)/i)
    .map((item) => item.trim())
    .filter(Boolean);
}
