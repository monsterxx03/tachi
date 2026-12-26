package dev.tachi.tailnet

import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.PowerManager
import android.provider.Settings
import dev.tachi.tailnetgo.Tailnetgo
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition
import java.io.File

/**
 * The JS side of the embedded tailnet node (src/api/tailnet.ts).
 *
 * All logic lives in mobile/tailnetgo, compiled into libs/tailnetgo.jar + libgojni.so by
 * gomobile. This class supplies the app-private state directory, manages the optional
 * foreground keep-alive service for Android lock-screen persistence, and walks the calls
 * across the bridge.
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
      appContext.reactContext?.let { TailnetKeepAliveService.stop(it) }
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

    AsyncFunction("setKeepAlive") { enabled: Boolean ->
      val ctx = appContext.reactContext ?: return@AsyncFunction false
      if (enabled) {
        TailnetKeepAliveService.start(ctx)
      } else {
        TailnetKeepAliveService.stop(ctx)
        false
      }
    }

    AsyncFunction("isIgnoringBatteryOptimizations") {
      val ctx = appContext.reactContext ?: return@AsyncFunction true
      if (Build.VERSION.SDK_INT < Build.VERSION_CODES.M) return@AsyncFunction true
      val pm = ctx.getSystemService(PowerManager::class.java) ?: return@AsyncFunction true
      pm.isIgnoringBatteryOptimizations(ctx.packageName)
    }

    AsyncFunction("requestIgnoreBatteryOptimizations") {
      val ctx = appContext.reactContext ?: return@AsyncFunction false
      if (Build.VERSION.SDK_INT < Build.VERSION_CODES.M) return@AsyncFunction true
      val pm = ctx.getSystemService(PowerManager::class.java)
      if (pm != null && pm.isIgnoringBatteryOptimizations(ctx.packageName)) {
        return@AsyncFunction true
      }
      val direct = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS).apply {
        data = Uri.parse("package:${ctx.packageName}")
        addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
      }
      try {
        ctx.startActivity(direct)
        true
      } catch (_: Throwable) {
        try {
          val fallback = Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS).apply {
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
          }
          ctx.startActivity(fallback)
          true
        } catch (_: Throwable) {
          false
        }
      }
    }
  }
}
