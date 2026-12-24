import { useCallback, useEffect, useState } from 'react'
import { AgentService } from '../bindings/github.com/monsterxx03/tachi/desktop'
import type { ComputerStatusVO } from '../bindings/github.com/monsterxx03/tachi/desktop'

// 设置页「工具与权限」组里那张电脑操作权限卡。
//
// 它不是 config leaf：开关（computer.enabled）是上面那行字段，这里画的
// 是那两行要用到的系统权限。状态读自后端的 GetComputerStatus（只 preflight，不弹询问），
// 缺哪一项就给哪一项「前往系统设置」的按钮——隐私与安全性页没有别的程序化打开办法。

type PermissionKind = 'accessibility' | 'screenCapture'

const ROWS: { kind: PermissionKind; name: string; why: string }[] = [
  { kind: 'accessibility', name: '辅助功能', why: '读取窗口里的按钮与文字，以及点击与键入' },
  { kind: 'screenCapture', name: '屏幕录制', why: '截取目标窗口的画面' },
]

export function ComputerCard() {
  const [st, setSt] = useState<ComputerStatusVO | null>(null)
  const [err, setErr] = useState('')
  const [notice, setNotice] = useState('')

  const load = useCallback(async () => {
    try {
      setSt(await AgentService.GetComputerStatus())
      setErr('')
    } catch (e) {
      setErr(String(e))
    }
  }, [])

  useEffect(() => { void load() }, [load])

  // 授权是在系统设置里点的，点完回到 Tachi 窗口时最该发生的事就是重读一次状态——
  // 否则卡片会停在「未授权」，像授权没生效。不轮询：一次焦点回到窗口就够了。
  useEffect(() => {
    const onFocus = () => { void load() }
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [load])

  const open = useCallback(async (kind: PermissionKind) => {
    setNotice('')
    try {
      await AgentService.OpenComputerPermission(kind)
    } catch (e) {
      setNotice(String(e))
    }
  }, [])

  const granted = useCallback(
    (kind: PermissionKind) => (kind === 'accessibility' ? st?.accessibility : st?.screenCapture) === true,
    [st],
  )

  return (
    <div className="set-section computer-card">
      <div className="set-section-head">
        系统权限
        <button className="btn ghost computer-card-recheck" onClick={() => void load()}>重新检测</button>
      </div>

      {err ? <div className="settings-error">读不到权限状态：{err}</div> : null}
      {notice ? <div className="settings-error">{notice}</div> : null}

      {st && !st.supported ? (
        <div className="set-note">这个构建不支持电脑操作（只在 macOS 桌面端可用）。</div>
      ) : null}

      {st && st.supported ? (
        <>
          <div className="set-note">
            在聊天框底部点「电脑模式」即可开启；首次使用前，macOS 需要授予下面两项权限。
            授权归这个应用，改完升级不用再来一次。
          </div>
          <div className="computer-card-rows">
            {ROWS.map((r) => {
              const ok = granted(r.kind)
              return (
                <div className="computer-card-row" key={r.kind}>
                  <span className="computer-card-name">{r.name}</span>
                  <span className="computer-card-why">{r.why}</span>
                  {ok ? (
                    <span className="computer-card-state computer-card-ok">已授权</span>
                  ) : (
                    <span className="computer-card-state computer-card-missing">
                      未授权
                      <button className="btn" onClick={() => void open(r.kind)}>前往系统设置</button>
                    </span>
                  )}
                </div>
              )
            })}
          </div>
          {st.accessibility && st.screenCapture ? null : (
            <div className="set-note">
              去系统设置里把开关打开，回来这页会自动重读；屏幕录制那一项如果还是「未授权」，
              退出并重开一次 Tachi。
            </div>
          )}
        </>
      ) : null}
    </div>
  )
}
