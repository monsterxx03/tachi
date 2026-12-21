package browser

import (
	"context"
	"fmt"
)

// audioMuteInitScript installs a reversible per-frame audio mute controller so
// Manager.SetMuted can mute/unmute HTMLMediaElement (<audio>/<video>, including
// elements inside open shadow roots and players that try to unmute themselves)
// and Web Audio API AudioContexts dynamically without restarting Chrome.
const audioMuteInitScript = `(function(initialMuted) {
  if (window.__tachiAudioCtl) {
    window.__tachiAudioCtl.setMuted(initialMuted);
    return;
  }
  const origDesc = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'muted');
  const desiredMuted = new WeakMap();
  const audioCtxs = new Set();
  const suspendedByUs = new WeakSet();
  let muted = !!initialMuted;

  const getOrigMuted = (el) => (origDesc && origDesc.get ? origDesc.get.call(el) : !!el.muted);
  const setOrigMuted = (el, v) => { if (origDesc && origDesc.set) origDesc.set.call(el, !!v); };

  const applyMedia = (el) => {
    if (!el || !(el instanceof HTMLMediaElement)) return;
    if (!desiredMuted.has(el)) desiredMuted.set(el, getOrigMuted(el));
    if (muted) {
      setOrigMuted(el, true);
    } else {
      setOrigMuted(el, !!desiredMuted.get(el));
    }
  };

  const walkMedia = (root) => {
    if (!root || !root.querySelectorAll) return;
    try {
      for (const el of root.querySelectorAll('audio, video')) applyMedia(el);
      for (const el of root.querySelectorAll('*')) {
        if (el.shadowRoot) walkMedia(el.shadowRoot);
      }
    } catch (e) {}
  };

  if (origDesc && origDesc.configurable) {
    Object.defineProperty(HTMLMediaElement.prototype, 'muted', {
      configurable: true,
      enumerable: origDesc.enumerable,
      get() {
        return getOrigMuted(this);
      },
      set(v) {
        desiredMuted.set(this, !!v);
        setOrigMuted(this, muted ? true : !!v);
      },
    });
  }

  const origPlay = HTMLMediaElement.prototype.play;
  if (typeof origPlay === 'function') {
    HTMLMediaElement.prototype.play = function(...args) {
      if (muted) {
        if (!desiredMuted.has(this)) desiredMuted.set(this, getOrigMuted(this));
        setOrigMuted(this, true);
      }
      return origPlay.apply(this, args);
    };
  }

  const enforceEvent = (e) => {
    if (muted && e && e.target instanceof HTMLMediaElement) applyMedia(e.target);
  };
  document.addEventListener('play', enforceEvent, true);
  document.addEventListener('playing', enforceEvent, true);
  document.addEventListener('volumechange', enforceEvent, true);

  const wrapAudioContext = (prop) => {
    const Orig = window[prop];
    if (typeof Orig !== 'function') return;
    const origResume = Orig.prototype && Orig.prototype.resume;
    if (typeof origResume === 'function') {
      Orig.prototype.resume = function(...args) {
        if (muted) {
          suspendedByUs.add(this);
          return Promise.resolve();
        }
        return origResume.apply(this, args);
      };
    }
    const Wrapped = function(...args) {
      const ctx = new Orig(...args);
      audioCtxs.add(typeof WeakRef === 'function' ? new WeakRef(ctx) : ctx);
      if (muted) {
        suspendedByUs.add(ctx);
        try { ctx.suspend(); } catch (e) {}
      }
      return ctx;
    };
    Wrapped.prototype = Orig.prototype;
    Object.setPrototypeOf(Wrapped, Orig);
    try { window[prop] = Wrapped; } catch (e) {}
  };
  wrapAudioContext('AudioContext');
  wrapAudioContext('webkitAudioContext');

  const applyAll = (nextMuted) => {
    muted = !!nextMuted;
    walkMedia(document);
    for (const entry of Array.from(audioCtxs)) {
      const ctx = entry && typeof entry.deref === 'function' ? entry.deref() : entry;
      if (!ctx || ctx.state === 'closed') {
        audioCtxs.delete(entry);
        continue;
      }
      try {
        if (muted) {
          if (ctx.state === 'running') {
            suspendedByUs.add(ctx);
            ctx.suspend();
          }
        } else if (suspendedByUs.has(ctx)) {
          suspendedByUs.delete(ctx);
          ctx.resume();
        }
      } catch (e) {}
    }
  };

  window.__tachiAudioCtl = { setMuted: applyAll };
  if (muted) applyAll(true);
})`

func audioInitSource(muted bool) string {
	return fmt.Sprintf("%s(%t);", audioMuteInitScript, muted)
}

func audioToggleExpr(muted bool) string {
	return fmt.Sprintf("(function(){ if (window.__tachiAudioCtl) { window.__tachiAudioCtl.setMuted(%t); } else { (%s)(%t); } })()", muted, audioMuteInitScript, muted)
}

// installAudioControlLocked installs (or replaces) the per-document audio mute
// hook on p and applies the current muted state across all live main-world
// execution contexts of p (including embedded iframes). opMu held.
func (p *Page) installAudioControlLocked(ctx context.Context, muted bool) {
	c := p.conn()
	if c == nil {
		return
	}
	p.mu.Lock()
	oldID := p.audioScriptID
	p.mu.Unlock()
	if oldID != "" {
		_ = c.callContext(ctx, p.SessionID, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{
			"identifier": oldID,
		}, nil)
	}
	var addRes struct {
		Identifier string `json:"identifier"`
	}
	if err := c.callContext(ctx, p.SessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": audioInitSource(muted),
	}, &addRes); err == nil {
		p.mu.Lock()
		p.audioScriptID = addRes.Identifier
		p.mu.Unlock()
	}
	p.applyAudioStateLocked(ctx, muted)
}

func (p *Page) applyAudioStateLocked(ctx context.Context, muted bool) {
	c := p.conn()
	if c == nil {
		return
	}
	expr := audioToggleExpr(muted)
	p.mu.Lock()
	var ctxIDs []int
	for id := range p.mainWorldCtxs {
		ctxIDs = append(ctxIDs, id)
	}
	p.mu.Unlock()
	if len(ctxIDs) == 0 {
		_ = c.callContext(ctx, p.SessionID, "Runtime.evaluate", map[string]any{
			"expression": expr,
		}, nil)
		return
	}
	for _, cid := range ctxIDs {
		_ = c.callContext(ctx, p.SessionID, "Runtime.evaluate", map[string]any{
			"expression": expr,
			"contextId":  cid,
		}, nil)
	}
}
