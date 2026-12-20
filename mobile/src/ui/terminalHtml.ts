export const TERMINAL_SHELL_HTML = `<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=3.0, user-scalable=yes" />
<style>
  html, body {
    margin: 0;
    padding: 0;
    height: 100%;
    overflow: hidden;
    background: #282c34;
    color: #ffffff;
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    font-size: 12px;
    line-height: 1.45;
    -webkit-text-size-adjust: 100%;
    -webkit-tap-highlight-color: transparent;
  }
  /* 滚动只发生在这个固定铺满 WebView 的容器里，不让文档本身滚动：iOS 上键盘弹出时
     WebView 的窗口变矮，文档级的 window.scrollTo 和 innerHeight 会把滚动位置算到内容之外
     （看到一片底色），收起键盘、窗口长回来才恢复。容器跟着 WebView 的实际大小走，
     scrollTop 永远被钳在内容范围内。 */
  #scroller {
    position: fixed;
    inset: 0;
    overflow: auto;
    -webkit-overflow-scrolling: touch;
    background: #282c34;
  }
  #screen {
    position: relative;
    padding: 10px 12px 24px;
    white-space: pre;
    box-sizing: border-box;
    width: max-content;
    min-width: 100%;
    min-height: 100%;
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
  /* A non-ASCII rune pinned to its grid column (width set inline to 1ch/2ch).
     A fallback glyph wider than one cell overflows into the next cell instead of
     pushing the rest of the row right, so rows stay on the grid and the cursor
     overlay lines up with the text. */
  .cell {
    display: inline-block;
    height: var(--row-h, 1.45em);
    line-height: var(--row-h, 1.45em);
    vertical-align: top;
    text-align: left;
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
<style id="term-style"></style>
<div id="scroller"><div id="screen"><span id="ruler">0000000000</span><div id="content"></div><span id="cursor"></span></div></div>
<script>
  (function () {
    var scrollerEl = document.getElementById('scroller');
    var contentEl = document.getElementById('content');
    var cursorEl = document.getElementById('cursor');
    var rulerEl = document.getElementById('ruler');
    var termStyleEl = document.getElementById('term-style');
    var lastState = null;
    var lastScrolledUp = false;
    var scrollRaf = 0;
    // 上一次画进去的行（按 HTML 片段比）。每次打字只重画变了的那几行 —— 整屏 innerHTML
    // 整个换掉的话，回滚越长节点越多，iOS WebKit 来不及铺完就只剩底色，要点一下屏幕才重绘。
    var lastRows = [];
    var lastStyle = null;
    var lastPlain = null;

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

    function isWideRune(cp) {
      return (
        (cp >= 0x1100 && cp <= 0x115f) || cp === 0x2329 || cp === 0x232a ||
        (cp >= 0x2e80 && cp <= 0x303e) || (cp >= 0x3041 && cp <= 0x33ff) ||
        (cp >= 0x3400 && cp <= 0x4dbf) || (cp >= 0x4e00 && cp <= 0xa4cf) ||
        (cp >= 0xa960 && cp <= 0xa97f) || (cp >= 0xac00 && cp <= 0xd7a3) ||
        (cp >= 0xf900 && cp <= 0xfaff) || (cp >= 0xfe10 && cp <= 0xfe19) ||
        (cp >= 0xfe30 && cp <= 0xfe6f) || (cp >= 0xff00 && cp <= 0xff60) ||
        (cp >= 0xffe0 && cp <= 0xffe6) || (cp >= 0x1f300 && cp <= 0x1f64f) ||
        (cp >= 0x1f680 && cp <= 0x1f6ff) || (cp >= 0x1f900 && cp <= 0x1f9ff) ||
        (cp >= 0x1fa70 && cp <= 0x1faff) || (cp >= 0x20000 && cp <= 0x3fffd)
      );
    }

    function runeWidth(cp) {
      if (cp < 0x20 || (cp >= 0x7f && cp < 0xa0) || cp === 0x200b || cp === 0x200c || cp === 0x200d || cp === 0xfeff) return 0;
      if ((cp >= 0x300 && cp <= 0x36f) || (cp >= 0xfe00 && cp <= 0xfe0f) || (cp >= 0xe0100 && cp <= 0xe01ef)) return 0;
      if (cp >= 0x1f3fb && cp <= 0x1f3ff) return 0;
      return isWideRune(cp) ? 2 : 1;
    }

    // Pin every non-ASCII rune of a row to its grid column; see desktop
    // terminal.tsx's wrapRowCells for why (fallback glyphs are wider than a cell).
    function cellSpan(content, cp) {
      var w = runeWidth(cp);
      if (w === 0) return content;
      return '<span class="cell" style="width:' + w + 'ch">' + content + '</span>';
    }

    var ROW_TOKEN_RE = /<[^>]*>|&#x[0-9a-fA-F]+;|&#\\d+;|[^<&]+|&/g;

    function wrapRowCells(row) {
      return row.replace(ROW_TOKEN_RE, function (tok) {
        if (tok.charAt(0) === '<') return tok;
        if (tok.charAt(0) === '&') {
          var m = /^&#(?:x([0-9a-fA-F]+)|(\\d+));$/.exec(tok);
          if (!m) return tok;
          var cp = m[1] ? parseInt(m[1], 16) : parseInt(m[2], 10);
          if (cp < 0x80) return tok;
          return cellSpan(tok, cp);
        }
        var out = '';
        for (var i = 0; i < tok.length; ) {
          var cp2 = tok.codePointAt(i);
          var ch = String.fromCodePoint(cp2);
          i += ch.length;
          out += cp2 < 0x80 ? ch : cellSpan(ch, cp2);
        }
        return out;
      });
    }

    // libghostty-vt's HTML formatter wraps the rows in one or more top-level
    // divs. A block boundary replaces the newline between rows, so turn it back
    // into a newline before splitting; a leftover root div would nest as a
    // block box and push every row below it down a line (cursor drifts).
    var ROOT_DIV_OPEN = '<div style="font-family: monospace; white-space: pre;">';
    var ROOT_DIV_BOUNDARY = '</div>' + ROOT_DIV_OPEN;

    // 把 libghostty 的整份 HTML 拆成 <style> 和一行一条的 HTML 片段；形状不认识时回 null，
    // 调用方退回整段 innerHTML。
    function splitTerminalHTML(html) {
      if (!html) return null;
      var m = html.match(/^([\\s\\S]*?<\\/style>)([\\s\\S]*)$/);
      if (!m) return null;
      var wrapped = m[2];
      if (wrapped.slice(0, ROOT_DIV_OPEN.length) !== ROOT_DIV_OPEN || wrapped.slice(-6) !== '</div>') return null;
      var body = wrapped.slice(ROOT_DIV_OPEN.length, wrapped.length - 6).split(ROOT_DIV_BOUNDARY).join('\\n');
      var parts = body.split('\\n');
      var rows = parts.map(function (row) {
        return '<div class="terminal-row">' + (row ? wrapRowCells(row) : '<br>') + '</div>';
      });
      return { style: m[1], rows: rows };
    }

    // 只换掉从第一条不同的行起往后的节点：打字回显通常只动最后一行。
    function renderRows(rows) {
      var n = Math.min(lastRows.length, rows.length);
      var i = 0;
      while (i < n && lastRows[i] === rows[i]) i++;
      if (i === lastRows.length && rows.length === lastRows.length) return;
      while (contentEl.childNodes.length > i) contentEl.removeChild(contentEl.lastChild);
      var tail = rows.slice(i).join('');
      if (tail) {
        var tpl = document.createElement('template');
        tpl.innerHTML = tail;
        contentEl.appendChild(tpl.content);
      }
      lastRows = rows;
    }

    function renderAll(html) {
      contentEl.innerHTML = html;
      lastRows = [];
      lastStyle = null;
      lastPlain = null;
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
      return (scrollerEl.scrollTop + scrollerEl.clientHeight) >= (scrollerEl.scrollHeight - 48);
    }

    function scrollToBottom() {
      scrollerEl.scrollTop = scrollerEl.scrollHeight;
    }

    function reportScroll() {
      var up = !nearBottom();
      if (up !== lastScrolledUp) {
        lastScrolledUp = up;
        post(up ? 'scroll:up' : 'scroll:bottom');
      }
    }

    scrollerEl.addEventListener('scroll', function () {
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
      var split = st.html ? splitTerminalHTML(st.html) : null;
      if (split) {
        if (split.style !== lastStyle) {
          // libghostty 的 style 段是整只 <style>…</style> 标签，塞进 <style> 元素的 textContent
          // 必须是纯 CSS —— 原样塞进去会被当成文字，调色板的 class 一条都不生效（颜色全没了）。
          var sm = split.style.match(/<style[^>]*>([\\s\\S]*?)<\\/style>/);
          termStyleEl.textContent = sm ? sm[1] : split.style;
          lastStyle = split.style;
        }
        if (lastPlain !== null) {
          // 从纯文本换回有样式的画面：清掉旧的整段
          contentEl.innerHTML = '';
          lastRows = [];
          lastPlain = null;
        }
        renderRows(split.rows);
      } else {
        var plain = '<pre class="plain">' + escapeHTML(st.plain || '（暂无输出）') + '</pre>';
        if (lastPlain !== plain) {
          renderAll(plain);
          lastPlain = plain;
        }
      }
      lastState = {
        showCursor: Boolean(st.showCursor),
        cursorX: st.cursorX || 0,
        cursorY: st.cursorY || 0,
        focused: Boolean(st.focused),
      };
      placeCursor(lastState);
      if (shouldStick) {
        scrollToBottom();
      }
      reportScroll();
    };

    window.__tachiFont = function (size) {
      if (!size) return;
      var stick = nearBottom();
      document.body.style.fontSize = size + 'px';
      if (lastState) placeCursor(lastState);
      if (stick) scrollToBottom();
      reportScroll();
    };

    window.__tachiFocus = function (focused) {
      if (!lastState) return;
      lastState.focused = Boolean(focused);
      placeCursor(lastState);
    };

    window.__tachiScrollBottom = function () {
      scrollToBottom();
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
