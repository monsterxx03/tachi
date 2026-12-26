import ExpoModulesCore
import Tailnetgo
import UIKit

/**
 * The JS side of the embedded tailnet node (src/api/tailnet.ts).
 *
 * All logic lives in mobile/tailnetgo, compiled into Tailnetgo.xcframework by gomobile.
 * This class supplies the app-private state directory, requests a brief iOS background
 * grace window on lock/switch so short interruptions do not drop the connection, and
 * tracks whether iOS expired that window (meaning sockets may have been reclaimed).
 */
public class TachiTailnetModule: Module {
  private let lock = NSLock()
  private var bgTaskId: UIBackgroundTaskIdentifier = .invalid
  private var bgExpired = false
  private var observers: [NSObjectProtocol] = []

  private func stateDir() -> String {
    let fm = FileManager.default
    let base = (try? fm.url(for: .applicationSupportDirectory, in: .userDomainMask, appropriateFor: nil, create: true))
      ?? fm.temporaryDirectory
    let dir = base.appendingPathComponent("tailnet", isDirectory: true)
    try? fm.createDirectory(at: dir, withIntermediateDirectories: true)
    // The node identity is this device's alone; never carry it to another phone via a backup.
    var url = dir
    var values = URLResourceValues()
    values.isExcludedFromBackup = true
    try? url.setResourceValues(values)
    return dir.path
  }

  private func setBackgroundExpired(_ value: Bool) {
    lock.lock()
    bgExpired = value
    lock.unlock()
  }

  private func consumeBackgroundExpired() -> Bool {
    lock.lock()
    let was = bgExpired
    bgExpired = false
    lock.unlock()
    return was
  }

  private func beginBackgroundGraceOnMain() {
    endBackgroundGraceOnMain()
    setBackgroundExpired(false)
    bgTaskId = UIApplication.shared.beginBackgroundTask(withName: "TachiTailnetGrace") { [weak self] in
      // iOS is about to suspend the process after the ~25–30s grace window.
      // Mark expired so the resume flow wakes/rebinds sockets immediately on unlock.
      DispatchQueue.main.async {
        guard let self else { return }
        self.setBackgroundExpired(true)
        self.endBackgroundGraceOnMain()
      }
    }
  }

  private func endBackgroundGraceOnMain() {
    if bgTaskId != .invalid {
      let id = bgTaskId
      bgTaskId = .invalid
      UIApplication.shared.endBackgroundTask(id)
    }
  }

  private func installLifecycleObservers() {
    let nc = NotificationCenter.default
    // Run synchronously on main so beginBackgroundTask registers before didEnterBackground returns.
    let bg = nc.addObserver(
      forName: UIApplication.didEnterBackgroundNotification,
      object: nil,
      queue: .main
    ) { [weak self] _ in
      self?.beginBackgroundGraceOnMain()
    }
    let fg = nc.addObserver(
      forName: UIApplication.willEnterForegroundNotification,
      object: nil,
      queue: .main
    ) { [weak self] _ in
      self?.endBackgroundGraceOnMain()
    }
    observers = [bg, fg]
  }

  private func removeLifecycleObservers() {
    let nc = NotificationCenter.default
    for obs in observers {
      nc.removeObserver(obs)
    }
    observers = []
    if Thread.isMainThread {
      endBackgroundGraceOnMain()
    } else {
      DispatchQueue.main.async { [weak self] in
        self?.endBackgroundGraceOnMain()
      }
    }
  }

  public func definition() -> ModuleDefinition {
    Name("TachiTailnet")

    OnCreate {
      self.installLifecycleObservers()
    }

    OnDestroy {
      self.removeLifecycleObservers()
    }

    AsyncFunction("start") { (authKey: String, hostname: String) -> String in
      var err: NSError?
      let out = TailnetgoStart(self.stateDir(), authKey, hostname, "", &err)
      return out
    }

    AsyncFunction("stop") { () -> Bool in
      TailnetgoStop()
      return true
    }

    AsyncFunction("status") { () -> String in
      return TailnetgoStatus()
    }

    AsyncFunction("wake") { () -> String in
      return TailnetgoWake()
    }

    AsyncFunction("consumeBackgroundExpired") { () -> Bool in
      return self.consumeBackgroundExpired()
    }

    AsyncFunction("peers") { () -> String in
      return TailnetgoPeers()
    }
  }
}
