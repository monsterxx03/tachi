import { hasTailnetAddress, isTailnetHost, mapTailnetUrl, tailnetAddresses } from './tailnet';

const GW = { addr: '127.0.0.1:4567', secret: 's3cr3t' };

describe('isTailnetHost', () => {
  it('recognises IPv4 tailnet addresses (100.64.0.0/10)', () => {
    expect(isTailnetHost('100.64.0.1')).toBe(true);
    expect(isTailnetHost('100.100.1.2')).toBe(true);
    expect(isTailnetHost('100.127.255.254')).toBe(true);
    expect(isTailnetHost('100.63.255.255')).toBe(false);
    expect(isTailnetHost('100.128.0.1')).toBe(false);
  });

  it('recognises the IPv6 prefix, brackets and MagicDNS names', () => {
    expect(isTailnetHost('[fd7a:115c:a1e0::1]')).toBe(true);
    expect(isTailnetHost('fd7a:115c:a1e0::2')).toBe(true);
    expect(isTailnetHost('my-mac.tail1234.ts.net')).toBe(true);
    expect(isTailnetHost('MY-MAC.TS.NET')).toBe(true);
  });

  it('leaves LAN, loopback and public hosts alone', () => {
    expect(isTailnetHost('192.168.1.10')).toBe(false);
    expect(isTailnetHost('10.0.0.2')).toBe(false);
    expect(isTailnetHost('127.0.0.1')).toBe(false);
    expect(isTailnetHost('example.com')).toBe(false);
    expect(isTailnetHost('')).toBe(false);
  });
});

describe('hasTailnetAddress', () => {
  it('flags a list that contains any tailnet address', () => {
    expect(hasTailnetAddress(['http://192.168.1.10:8787'])).toBe(false);
    expect(hasTailnetAddress(['http://192.168.1.10:8787', 'http://100.82.88.50:8787'])).toBe(true);
    expect(hasTailnetAddress(['https://my-mac.tail1234.ts.net'])).toBe(true);
    expect(hasTailnetAddress(['http://[fd7a:115c:a1e0::1]:8787'])).toBe(true);
    expect(hasTailnetAddress([])).toBe(false);
    expect(hasTailnetAddress(['not a url', 'http://100.63.0.1:8787'])).toBe(false);
  });

  it('keeps only the tailnet URLs', () => {
    expect(
      tailnetAddresses(['http://192.168.1.10:8787', 'http://100.82.88.50:8787', 'https://nas.tail1234.ts.net']),
    ).toEqual(['http://100.82.88.50:8787', 'https://nas.tail1234.ts.net']);
    expect(tailnetAddresses([])).toEqual([]);
  });
});

describe('mapTailnetUrl', () => {
  it('rewrites http tailnet URLs through the gateway', () => {
    expect(mapTailnetUrl('http://100.100.1.2:8787/v1/ping?x=1', GW)).toBe(
      'http://127.0.0.1:4567/s3cr3t/t/100.100.1.2:8787/v1/ping?x=1',
    );
  });

  it('fills in the default port when the URL has none', () => {
    expect(mapTailnetUrl('http://100.100.1.2', GW)).toBe(
      'http://127.0.0.1:4567/s3cr3t/t/100.100.1.2:80',
    );
  });

  it('rewrites WebSocket URLs (the live session stream)', () => {
    expect(mapTailnetUrl('ws://100.100.1.2:8787/v1/ws?token=abc', GW)).toBe(
      'ws://127.0.0.1:4567/s3cr3t/t/100.100.1.2:8787/v1/ws?token=abc',
    );
  });

  it('keeps IPv6 addresses bracketed in the target', () => {
    expect(mapTailnetUrl('http://[fd7a:115c:a1e0::1]:8787/v1/ping', GW)).toBe(
      'http://127.0.0.1:4567/s3cr3t/t/[fd7a:115c:a1e0::1]:8787/v1/ping',
    );
  });

  it('does not touch non-tailnet URLs', () => {
    expect(mapTailnetUrl('http://192.168.1.10:8787/v1/ping', GW)).toBe('http://192.168.1.10:8787/v1/ping');
    expect(mapTailnetUrl('http://127.0.0.1:9797/v1/ping', GW)).toBe('http://127.0.0.1:9797/v1/ping');
  });

  it('passes everything through when no node is running', () => {
    expect(mapTailnetUrl('http://100.100.1.2:8787/v1/ping', null)).toBe('http://100.100.1.2:8787/v1/ping');
  });

  it('leaves https/wss untouched (the gateway is plain http)', () => {
    expect(mapTailnetUrl('https://100.100.1.2:8787/v1/ping', GW)).toBe('https://100.100.1.2:8787/v1/ping');
    expect(mapTailnetUrl('wss://100.100.1.2:8787/v1/ws', GW)).toBe('wss://100.100.1.2:8787/v1/ws');
  });

  it('keeps the fragment', () => {
    expect(mapTailnetUrl('http://x.ts.net/a?b=1#frag', GW)).toBe(
      'http://127.0.0.1:4567/s3cr3t/t/x.ts.net:80/a?b=1#frag',
    );
  });
});
