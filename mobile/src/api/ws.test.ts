import { MobileSocket } from './ws';

class FakeWebSocket {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;

  static instances: FakeWebSocket[] = [];

  readyState = FakeWebSocket.CONNECTING;
  sent: string[] = [];
  closed = false;
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onerror: (() => void) | null = null;
  onclose: (() => void) | null = null;

  constructor(public url: string) {
    FakeWebSocket.instances.push(this);
  }

  send(data: string): void {
    this.sent.push(data);
  }

  close(): void {
    this.closed = true;
    this.readyState = FakeWebSocket.CLOSED;
  }

  triggerOpen(): void {
    this.readyState = FakeWebSocket.OPEN;
    this.onopen?.();
  }
}

describe('MobileSocket resume behaviour', () => {
  const origWebSocket = globalThis.WebSocket;

  beforeEach(() => {
    FakeWebSocket.instances = [];
    (globalThis as unknown as { WebSocket: unknown }).WebSocket = FakeWebSocket;
  });

  afterEach(() => {
    (globalThis as unknown as { WebSocket: unknown }).WebSocket = origWebSocket;
  });

  it('does not open a duplicate socket when subscribe runs while connecting', () => {
    const sock = new MobileSocket(
      { baseUrl: 'http://100.82.1.2:8787', token: 'tok' },
      { onEvent: () => undefined },
    );
    sock.forceReconnect();
    sock.subscribe('sess-1');

    expect(FakeWebSocket.instances).toHaveLength(1);
    expect(sock.isOpen()).toBe(false);

    FakeWebSocket.instances[0].triggerOpen();
    expect(sock.isOpen()).toBe(true);
    expect(FakeWebSocket.instances[0].sent).toContain(JSON.stringify({ type: 'open', sessionId: 'sess-1' }));

    sock.close();
  });

  it('closes a superseded socket that opens late', () => {
    const sock = new MobileSocket(
      { baseUrl: 'http://100.82.1.2:8787', token: 'tok' },
      { onEvent: () => undefined },
    );
    sock.forceReconnect();
    const first = FakeWebSocket.instances[0];
    sock.forceReconnect();
    const second = FakeWebSocket.instances[1];

    first.closed = false;
    first.triggerOpen();
    expect(first.closed).toBe(true);

    second.triggerOpen();
    expect(sock.isOpen()).toBe(true);
    sock.close();
  });
});
