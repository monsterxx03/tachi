import ExpoModulesCore
import Tailnetgo

/**
 * The JS side of the embedded tailnet node (src/api/tailnet.ts).
 *
 * All logic lives in mobile/tailnetgo, compiled into Tailnetgo.xcframework by gomobile.
 * This class only supplies the app-private state directory and walks the calls across
 * the bridge; the three methods return (or take) the JSON strings Go defines.
 */
public class TachiTailnetModule: Module {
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

  public func definition() -> ModuleDefinition {
    Name("TachiTailnet")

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

    AsyncFunction("peers") { () -> String in
      return TailnetgoPeers()
    }
  }
}
