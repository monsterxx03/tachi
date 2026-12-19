export const TERMINAL_SHELL_HTML = `<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=3.0, user-scalable=yes" />
<style>
  html, body {
    margin: 0;
    padding: 0;
    background: #282c34;
    color: #ffffff;
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    font-size: 12px;
    line-height: 1.45;
    -webkit-text-size-adjust: 100%;
    -webkit-tap-highlight-color: transparent;
  }
  #screen {
    position: relative;
    padding: 10px 12px 24px;
    white-space: pre;
    overflow-x: auto;
    min-height: 100vh;
    box-sizing: border-box;
  }
  #content > div, pre.plain {
    margin: 0;
    font-family: inherit !important;
    font-size: inherit;
    line-height: var(--row-h, 1.45em);
    white-space: pre;
  }
  .terminal-row {
    height: var(--row-h, 1.45em);
    line-height: var(--row-h, 1.45em);
    white-space: pre;
  }
  .mock-vt { white-space: pre; }
  #ruler {
    position: absolute;
    left: 0;
    top: 0;
    visibility: hidden;
    pointer-events: none;
    white-space: pre;
    font-family: inherit;
    font-size: inherit;
    line-height: 1.45;
  }
  #cursor {
    position: absolute;
    display: none;
    pointer-events: none;
    box-sizing: border-box;
    background: transparent;
    border: 1px solid rgba(255, 255, 255, 0.55);
  }
  #cursor.focused {
    border: none;
    background: rgba(255, 255, 255, 0.72);
    animation: blink 1.1s steps(1, end) infinite;
  }
  @keyframes blink {
    0%, 49% { opacity: 1; }
    50%, 100% { opacity: 0.15; }
  }
</style>
</head>
<body>
<div id="screen"><span id="ruler">0000000000</span><div id="content"></div><span id="cursor"></span></div>
<script>
  (function () {
    var contentEl = document.getElementById('content');
    var cursorEl = document.getElementById('cursor');
    var rulerEl = document.getElementById('ruler');
    var lastState = null;
    var lastScrolledUp = false;
    var scrollRaf = 0;

    function post(msg) {
      if (window.ReactNativeWebView) {
        window.ReactNativeWebView.postMessage(msg);
      }
    }

    function escapeHTML(s) {
      return String(s)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;');
    }

    function formatTerminalRowsHTML(html) {
      if (!html) return '';
      var m = html.match(/^([\\s\\S]*?<\\/style><div[^>]*>)([\\s\\S]*)(<\\/div>)$/);
      if (!m) return html;
      var parts = m[2].split('\\n');
      var rows = parts.map(function (row) {
        return '<div class="terminal-row">' + (row || '<br>') + '</div>';
      }).join('');
      return m[1] + rows + m[3];
    }

    function measureCell() {
      if (!rulerEl) return null;
      var r = rulerEl.getBoundingClientRect();
      var cw = r.width / 10;
      var ch = r.height;
      if (cw <= 0 || ch <= 0) return null;
      // Lock row height to the exact measured pixel height so cursor never drifts over long output.
      document.documentElement.style.setProperty('--row-h', ch + 'px');
      return { cw: cw, ch: ch };
    }

    function placeCursor(st) {
      if (!cursorEl || !st || !st.showCursor) {
        if (cursorEl) cursorEl.style.display = 'none';
        return;
      }
      var cell = measureCell();
      if (!cell) {
        cursorEl.style.display = 'none';
        return;
      }
      cursorEl.style.display = 'block';
      cursorEl.style.width = Math.max(cell.cw, 2) + 'px';
      cursorEl.style.height = cell.ch + 'px';
      cursorEl.style.left = (12 + Math.max(0, st.cursorX || 0) * cell.cw) + 'px';
      cursorEl.style.top = (10 + Math.max(0, st.cursorY || 0) * cell.ch) + 'px';
      cursorEl.className = st.focused ? 'focused' : '';
    }

    function nearBottom() {
      var doc = document.documentElement;
      return (window.scrollY + window.innerHeight) >= (doc.scrollHeight - 48);
    }

    function reportScroll() {
      var up = !nearBottom();
      if (up !== lastScrolledUp) {
        lastScrolledUp = up;
        post(up ? 'scroll:up' : 'scroll:bottom');
      }
    }

    window.addEventListener('scroll', function () {
      if (scrollRaf) return;
      scrollRaf = window.requestAnimationFrame(function () {
        scrollRaf = 0;
        reportScroll();
      });
    }, { passive: true });

    window.__tachiRender = function (st) {
      if (!contentEl) return;
      var shouldStick = Boolean(st.snapBottom) || !lastState || nearBottom();
      if (st.fontSize) {
        document.body.style.fontSize = st.fontSize + 'px';
      }
      var nextContent = st.html
        ? formatTerminalRowsHTML(st.html)
        : '<pre class="plain">' + escapeHTML(st.plain || '（暂无输出）') + '</pre>';
      if (!lastState || lastState._raw !== nextContent) {
        contentEl.innerHTML = nextContent;
      }
      lastState = {
        _raw: nextContent,
        showCursor: Boolean(st.showCursor),
        cursorX: st.cursorX || 0,
        cursorY: st.cursorY || 0,
        focused: Boolean(st.focused),
      };
      placeCursor(lastState);
      if (shouldStick) {
        window.scrollTo(0, document.body.scrollHeight);
      }
      reportScroll();
    };

    window.__tachiFont = function (size) {
      if (!size) return;
      var stick = nearBottom();
      document.body.style.fontSize = size + 'px';
      if (lastState) placeCursor(lastState);
      if (stick) window.scrollTo(0, document.body.scrollHeight);
      reportScroll();
    };

    window.__tachiFocus = function (focused) {
      if (!lastState) return;
      lastState.focused = Boolean(focused);
      placeCursor(lastState);
    };

    window.__tachiScrollBottom = function () {
      window.scrollTo(0, document.body.scrollHeight);
      reportScroll();
    };

    var sx = 0, sy = 0, moved = false, hadMultiTouch = false;
    document.addEventListener('touchstart', function (e) {
      if (!e.touches || !e.touches[0]) return;
      if (e.touches.length > 1) {
        hadMultiTouch = true;
        return;
      }
      hadMultiTouch = false;
      sx = e.touches[0].clientX;
      sy = e.touches[0].clientY;
      moved = false;
    }, { passive: true });
    document.addEventListener('touchmove', function (e) {
      if (!e.touches || !e.touches[0]) return;
      if (e.touches.length > 1) {
        hadMultiTouch = true;
        return;
      }
      if (Math.abs(e.touches[0].clientX - sx) > 8 || Math.abs(e.touches[0].clientY - sy) > 8) {
        moved = true;
      }
    }, { passive: true });
    document.addEventListener('touchend', function (e) {
      if (e.touches && e.touches.length > 0) return;
      if (!moved && !hadMultiTouch) {
        post('focus');
      }
      hadMultiTouch = false;
    }, { passive: true });
  })();
</script>
</body>
</html>`;

export const TERMINAL_WEB_SOURCE = { html: TERMINAL_SHELL_HTML };
