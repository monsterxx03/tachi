import { useEffect, useState } from 'react'
import { Events } from '@wailsio/runtime'

// 点击前的高亮圈 —— main.tsx 按查询参数挑中的第四个页面（desktop/computer_bar.go 的 cue 窗口）。
//
// 窗口本身只在提示的那 240ms 出现（Go 侧 Show 后发 computer:cue，再定时 Hide）。每次
// computer:cue 换一个 key 重挂这个圈，动画从头播：不重挂的话窗口下次出现时会在无限循环
// 动画的随机一帧上，可能正好是 opacity 0。
export default function ComputerCue() {
  const [gen, setGen] = useState(0)
  useEffect(() => {
    const off = Events.On('computer:cue', () => setGen((n) => n + 1))
    return () => off()
  }, [])
  return (
    <div className="computer-cue">
      <span className="computer-cue-ring" key={gen} />
    </div>
  )
}
