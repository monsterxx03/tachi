package dev.tachi.tailnet

import dev.tachi.tailnetgo.Tailnetgo
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition
import java.io.File

/**
 * The JS side of the embedded tailnet node (src/api/tailnet.ts).
 *
 * All logic lives in mobile/tailnetgo, compiled into libs/tailnetgo.aar by gomobile. This
 * class only supplies the app-private state directory and walks the calls across the
 * bridge; the three methods return (or take) the JSON strings Go defines.
 */
class TachiTailnetModule : Module() {
  private fun stateDir(): String {
    val ctx = appContext.reactContext
      ?: throw IllegalStateException("tailnet: app context is not available")
    val dir = File(ctx.filesDir, "tailnet")
    if (!dir.exists()) dir.mkdirs()
    return dir.absolutePath
  }

  override fun definition() = ModuleDefinition {
    Name("TachiTailnet")

    AsyncFunction("start") { authKey: String, hostname: String ->
      Tailnetgo.start(stateDir(), authKey, hostname, "")
    }

    AsyncFunction("stop") {
      Tailnetgo.stop()
    }

    AsyncFunction("status") {
      Tailnetgo.status()
    }

    AsyncFunction("wake") {
      Tailnetgo.wake()
    }

    AsyncFunction("peers") {
      Tailnetgo.peers()
    }
  }
}
