import React from 'react'
import ReactDOM from 'react-dom/client'
import App from './App'
import Launcher from './launcher'
import ComputerBar from './computerbar'
import ComputerCue from './computercue'

// One bundle, two windows. The main window loads "/" and gets the conversation; the launcher panel
// (desktop/launcher.go) loads "/?window=launcher" and gets the launcher. The query string is what
// tells them apart — see launcher.go's launcherURL.
const winParam = new URLSearchParams(window.location.search).get('window')
const isLauncher = winParam === 'launcher'
const isComputerBar = winParam === 'computerbar'
const isComputerCue = winParam === 'computercue'
if (isLauncher) {
  // The panel floats over the desktop, so the page underneath it must be see-through; the panel's
  // own sheet draws the only opaque surface (public/launcher.css).
  document.documentElement.classList.add('is-launcher')
} else if (isComputerBar) {
  // The computer-use status bar (desktop/computer_bar.go) floats the same way (public/computerbar.css).
  document.documentElement.classList.add('is-computerbar')
} else if (isComputerCue) {
  // The pre-click highlight ring (desktop/computer_bar.go's cue window; public/computercue.css).
  document.documentElement.classList.add('is-computercue')
} else {
  // Native macOS windows soften their chrome and selection fills when unfocused. Mirroring
  // window focus onto <html> lets every rail, selection card and accent control respond in CSS
  // without wiring React state through the whole tree.
  const syncFocus = () => {
    document.documentElement.classList.toggle('is-window-inactive', !document.hasFocus())
  }
  window.addEventListener('focus', syncFocus)
  window.addEventListener('blur', syncFocus)
}

ReactDOM.createRoot(document.getElementById('root') as HTMLElement).render(
  <React.StrictMode>{isLauncher ? <Launcher /> : isComputerBar ? <ComputerBar /> : isComputerCue ? <ComputerCue /> : <App />}</React.StrictMode>,
)
