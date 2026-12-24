import { useCallback, useEffect, useRef, useState } from 'react'
import { Events } from '@wailsio/runtime'
import { ComputerService, type ComputerBarStateVO } from '../bindings/github.com/monsterxx03/tachi/desktop'

// 电脑操作的状态浮条 —— main.tsx 按查询参数挑中的第三个页面（desktop/computer_bar.go）。
//
// 它只在 ComputerAct 进行时出现：显示正在操作哪个软件、哪一步，带「暂停 / 停止」。
// 状态有两个来源：挂载时问一次 ComputerService.State()（窗口出现之前可能已经错过
// 事件），之后靠 computer:bar 事件更新。按钮只是把意图交给后端；画出来的永远是
// 后端下一帧说的样子（暂停后要等 State 变回来才翻按钮，不在这里抢着翻）。
//
// 暂停时（被你的键鼠停住，或者一次「交给你接管」）多一个「纠正」：它把这一条换成一
// 行输入框，打一句话按回车就交回给等待中的工具调用——序列当场停下，模型下一轮就读到
// 这句话。继续 / 停止与它并列。

export default function ComputerBar() {
  const [st, setSt] = useState<ComputerBarStateVO | null>(null)
  const [busy, setBusy] = useState('')
  const [editing, setEditing] = useState(false)
  const [note, setNote] = useState('')
  const [bgError, setBgError] = useState('')
  const inputRef = useRef<HTMLInputElement | null>(null)

  const load = useCallback(async () => {
    try {
      setSt(await ComputerService.State())
    } catch {
      /* 读不到就画上一帧；下一次事件会纠正 */
    }
  }, [])

  useEffect(() => {
    void load()
    const off = Events.On('computer:bar', (ev: { data?: ComputerBarStateVO }) => {
      if (ev?.data) {
        setSt(ev.data)
        setBgError('')
      }
    })
    return () => off()
  }, [load])

  // 不再暂停了（继续 / 停止 / 序列已经结束）就收起输入框，别把半句话留到下一次。
  const paused = !!st?.paused
  useEffect(() => {
    if (!paused) {
      setEditing(false)
      setNote('')
    }
  }, [paused])

  useEffect(() => {
    if (editing) inputRef.current?.focus()
  }, [editing])

  const act = useCallback(async (what: 'Pause' | 'Resume' | 'Stop') => {
    setBusy(what)
    setBgError('')
    try {
      await ComputerService[what]()
    } finally {
      setBusy('')
    }
  }, [])

  const switchToBackground = useCallback(async () => {
    setBusy('Background')
    setBgError('')
    try {
      await ComputerService.SwitchToBackground()
    } catch (err) {
      const msg = typeof err === 'string' ? err : err instanceof Error ? err.message : ''
      setBgError(msg || '切换后台失败')
    } finally {
      setBusy('')
    }
  }, [])

  const switchToForeground = useCallback(async () => {
    setBusy('Foreground')
    setBgError('')
    try {
      await ComputerService.SwitchToForeground()
    } catch (err) {
      const msg = typeof err === 'string' ? err : err instanceof Error ? err.message : ''
      setBgError(msg || '切回前台失败')
    } finally {
      setBusy('')
    }
  }, [])

  const exitMode = useCallback(async () => {
    setBusy('Exit')
    setBgError('')
    try {
      await ComputerService.ExitMode()
    } finally {
      setBusy('')
    }
  }, [])

  const sendCorrection = useCallback(async () => {
    const text = note.trim()
    if (!text) return
    setBusy('Correct')
    try {
      await ComputerService.Correct(text)
      setEditing(false)
      setNote('')
    } finally {
      setBusy('')
    }
  }, [note])

  if (!st || (!st.mode && !st.active && !st.lingering)) {
    return <div className="computer-bar is-idle" />
  }

  const inBackground = !!(st.backgroundMode || st.onVirtualDisplay)
  const modeBtn = inBackground ? (
    <button
      className="computer-bar-btn"
      disabled={!!busy}
      onClick={() => void switchToForeground()}
      title="切回前台模式，把窗口从虚拟桌面搬回主屏"
    >
      {busy === 'Foreground' ? '切换中…' : '切前台'}
    </button>
  ) : st.canBackground ? (
    <button
      className="computer-bar-btn"
      disabled={!!busy}
      onClick={() => void switchToBackground()}
      title="切到后台模式，把当前窗口放到虚拟桌面并打开右侧电脑画面面板"
    >
      {busy === 'Background' ? '切换中…' : '切后台'}
    </button>
  ) : null

  const exitBtn = st.mode ? (
    <button
      className="computer-bar-btn"
      disabled={!!busy}
      onClick={() => void exitMode()}
      title="退出电脑模式，恢复常规对话工具"
    >
      退出
    </button>
  ) : null

  // 待命（电脑模式开着但此刻没在执行动作）或余辉期：横显一条干净状态条，带前/后台切换与「退出」。
  if (!st.active && (st.mode || st.lingering)) {
    const label = bgError
      || (st.lingering && st.app ? `电脑模式 · ${st.app}` : '电脑模式 · 待命')
    return (
      <div className={`computer-bar${st.mode ? ' is-standby' : ' is-lingering'}`}>
        <span className="computer-bar-dot" aria-hidden="true" />
        <div className="computer-bar-text">
          <span className="computer-bar-main">{label}</span>
        </div>
        {modeBtn || exitBtn ? (
          <div className="computer-bar-actions">
            {modeBtn}
            {exitBtn}
          </div>
        ) : null}
        {st.lingering && st.stopHotkey ? <span className="computer-bar-key" title="全局急停快捷键">{st.stopHotkey}</span> : null}
      </div>
    )
  }

  if (paused && editing) {
    return (
      <div className="computer-bar is-paused is-editing">
        <span className="computer-bar-dot" aria-hidden="true" />
        <input
          ref={inputRef}
          className="computer-bar-input"
          value={note}
          placeholder="告诉它哪里不对、该怎么改…"
          disabled={!!busy}
          onChange={(e) => setNote(e.target.value)}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing) return
            if (e.key === 'Enter') { e.preventDefault(); void sendCorrection() }
            if (e.key === 'Escape') { e.preventDefault(); setEditing(false) }
          }}
        />
        <div className="computer-bar-actions">
          <button className="computer-bar-btn primary" disabled={!!busy || !note.trim()} onClick={() => void sendCorrection()}>发送</button>
          <button className="computer-bar-btn" disabled={!!busy} onClick={() => setEditing(false)}>取消</button>
        </div>
      </div>
    )
  }

  return (
    <div className={`computer-bar${paused ? ' is-paused' : ''}`}>
      <span className="computer-bar-dot" aria-hidden="true" />
      <div className="computer-bar-text">
        {bgError ? (
          <span className="computer-bar-main">{bgError}</span>
        ) : paused ? (
          <span className="computer-bar-main">
            {st.handoff ? '需要你处理：' : '已暂停：'}
            {st.reason || '等待你决定'}
          </span>
        ) : (
          <span className="computer-bar-main">
            正在操作：<strong>{st.app}</strong>
            {st.action ? <span className="computer-bar-step"> · {st.action}</span> : null}
          </span>
        )}
      </div>
      <div className="computer-bar-actions">
        {modeBtn}
        {paused ? (
          <>
            <button className="computer-bar-btn" disabled={!!busy} onClick={() => setEditing(true)} title="插一句话纠正它">纠正</button>
            <button className="computer-bar-btn primary" disabled={!!busy} onClick={() => act('Resume')}>继续</button>
          </>
        ) : (
          <button className="computer-bar-btn" disabled={!!busy} onClick={() => act('Pause')}>暂停</button>
        )}
        <button className="computer-bar-btn danger" disabled={!!busy} onClick={() => act('Stop')}>停止</button>
      </div>
      {st.stopHotkey ? <span className="computer-bar-key" title="全局急停快捷键">{st.stopHotkey}</span> : null}
    </div>
  )
}
