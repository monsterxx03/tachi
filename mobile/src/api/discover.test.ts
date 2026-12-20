import {
  discoverInstances,
  instancesFromFound,
  isTachiPing,
  pairingFromDiscovery,
  pairDiscovered,
  peerUrls,
} from './discover';
import type { PingResult } from './client';
import type { TailnetPeer } from './tailnet';

function peer(name: string, ips: string[], online = true): TailnetPeer {
  return { name, ips, online };
}

function pingTachi(hostname: string, extra: Partial<PingResult> = {}): PingResult {
  return { ok: true, name: 'tachi-desktop', hostname, deviceId: `id-${hostname}`, urls: [], ...extra };
}

describe('isTachiPing', () => {
  it('recognises a Tachi ping answer and nothing else', () => {
    expect(isTachiPing(pingTachi('x'))).toBe(true);
    expect(isTachiPing({ ok: true, name: 'tachi-mockapi' })).toBe(true);
    expect(isTachiPing({ ok: true, name: 'something-else' })).toBe(false);
    expect(isTachiPing({ ok: false, name: 'tachi-desktop' })).toBe(false);
    expect(isTachiPing(null)).toBe(false);
  });
});

describe('peerUrls', () => {
  it('prefers the IPv4 tailnet address and brackets IPv6 ones', () => {
    expect(peerUrls(peer('a', ['fd7a:115c:a1e0::1', '100.100.1.2']))).toEqual([
      'http://100.100.1.2:8787',
      'http://[fd7a:115c:a1e0::1]:8787',
    ]);
  });

  it('returns nothing for a peer with no addresses', () => {
    expect(peerUrls(peer('a', []))).toEqual([]);
  });
});

describe('discoverInstances', () => {
  it('probes online peers, finds the Tachi ones and ignores other services', async () => {
    const peers = [
      peer('tachi-home', ['100.100.1.2']),
      peer('random-box', ['100.100.1.3']),
      peer('offline-tachi', ['100.100.1.4'], false),
    ];
    const seen: string[] = [];
    const probe = async (url: string): Promise<PingResult> => {
      seen.push(url);
      if (url.includes('100.100.1.2')) return pingTachi('home');
      return { ok: true, name: 'some-other-service' };
    };
    const found = await discoverInstances(peers, probe);
    expect(found.map((f) => f.url)).toEqual(['http://100.100.1.2:8787']);
    expect(found[0].ping.hostname).toBe('home');
    expect(found[0].peer.name).toBe('tachi-home');
    expect(seen).not.toContain('http://100.100.1.4:8787');
  });

  it('falls through to the next address when the first one fails', async () => {
    const peers = [peer('tachi', ['100.100.1.2', 'fd7a:115c:a1e0::1'])];
    const probe = async (url: string): Promise<PingResult> => {
      if (url.includes('100.100.1.2')) throw new Error('timeout');
      return pingTachi('tachi');
    };
    const found = await discoverInstances(peers, probe);
    expect(found.map((f) => f.url)).toEqual(['http://[fd7a:115c:a1e0::1]:8787']);
  });
});

describe('instancesFromFound', () => {
  it('lists only the Tachi instances that answered, with their tailnet status', () => {
    const found = [
      {
        url: 'http://100.100.1.2:8787',
        ping: pingTachi('nas'),
        peer: { ...peer('tachi-nas', ['100.100.1.2']), path: 'direct 1.2.3.4:41641', latencyMs: 12.4 },
      },
      {
        url: 'http://100.100.1.5:8787',
        ping: pingTachi(''),
        peer: peer('box', ['100.100.1.5']),
      },
    ];
    expect(instancesFromFound(found)).toEqual([
      {
        name: 'box',
        url: 'http://100.100.1.5:8787',
        ping: found[1].ping,
        path: undefined,
        latencyMs: undefined,
      },
      {
        name: 'nas',
        url: 'http://100.100.1.2:8787',
        ping: found[0].ping,
        path: 'direct 1.2.3.4:41641',
        latencyMs: 12.4,
      },
    ]);
  });
});

describe('pairingFromDiscovery', () => {
  it('starts the address list with the tailnet address that answered and keeps the server list', () => {
    const p = pingTachi('nas', {
      deviceId: 'dev-1',
      urls: ['http://192.168.5.14:8787', 'http://100.100.1.2:8787'],
    });
    const pairing = pairingFromDiscovery('http://100.100.1.2:8787', p, { token: 'tok', deviceId: 'dev-1' });
    expect(pairing).toEqual({
      baseUrl: 'http://100.100.1.2:8787',
      token: 'tok',
      urls: ['http://100.100.1.2:8787', 'http://192.168.5.14:8787'],
      deviceId: 'dev-1',
    });
  });

  it('refuses an empty token', () => {
    expect(pairingFromDiscovery('http://100.100.1.2:8787', pingTachi('x'), { token: '  ' })).toBeNull();
  });
});

describe('pairDiscovered', () => {
  it('returns null instead of throwing when the pairing call fails', async () => {
    const found = await pairDiscovered('http://100.100.1.2:8787', pingTachi('x'), async () => {
      throw new Error('403');
    });
    expect(found).toBeNull();
  });
});
