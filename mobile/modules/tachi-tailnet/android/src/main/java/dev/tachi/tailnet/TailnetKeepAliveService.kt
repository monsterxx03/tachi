package dev.tachi.tailnet

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Optional Android foreground service that keeps the embedded tsnet node alive while
 * the screen is locked, without claiming the system VPN slot.
 *
 * It shows a silent, low-priority ongoing notification so Android allows the process
 * to maintain network sockets in the background. Users toggle this in the Tailnet card.
 */
class TailnetKeepAliveService : Service() {
  override fun onBind(intent: Intent?): IBinder? = null

  override fun onCreate() {
    super.onCreate()
    ensureChannel()
  }

  override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
    if (intent?.action == ACTION_STOP) {
      running.set(false)
      stopForeground(STOP_FOREGROUND_REMOVE)
      stopSelf()
      return START_NOT_STICKY
    }
    ensureChannel()
    val notification = buildNotification()
    try {
      if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
        startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
      } else {
        startForeground(NOTIFICATION_ID, notification)
      }
      running.set(true)
    } catch (_: Throwable) {
      running.set(false)
      stopSelf()
    }
    return START_NOT_STICKY
  }

  override fun onTaskRemoved(rootIntent: Intent?) {
    running.set(false)
    stopForeground(STOP_FOREGROUND_REMOVE)
    stopSelf()
    super.onTaskRemoved(rootIntent)
  }

  override fun onDestroy() {
    running.set(false)
    stopForeground(STOP_FOREGROUND_REMOVE)
    super.onDestroy()
  }

  private fun ensureChannel() {
    if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
    val nm = getSystemService(NotificationManager::class.java) ?: return
    if (nm.getNotificationChannel(CHANNEL_ID) != null) return
    val channel = NotificationChannel(
      CHANNEL_ID,
      "后台连接",
      NotificationManager.IMPORTANCE_LOW
    ).apply {
      description = "锁屏期间保持 Tailscale 连接不断线"
      setShowBadge(false)
      setSound(null, null)
      enableVibration(false)
    }
    nm.createNotificationChannel(channel)
  }

  @Suppress("DEPRECATION")
  private fun buildNotification(): Notification {
    val builder = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
      Notification.Builder(this, CHANNEL_ID)
    } else {
      Notification.Builder(this)
    }

    val launchIntent = packageManager.getLaunchIntentForPackage(packageName)?.apply {
      addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP)
    }
    val pending = launchIntent?.let {
      PendingIntent.getActivity(
        this,
        0,
        it,
        PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
      )
    }

    val iconRes = applicationInfo.icon.takeIf { it != 0 } ?: android.R.drawable.ic_dialog_info

    builder
      .setSmallIcon(iconRes)
      .setContentTitle("Tachi 保持连接中")
      .setContentText("锁屏期间维持 Tailscale 连接，点此返回")
      .setOngoing(true)
      .setOnlyAlertOnce(true)
      .setCategory(Notification.CATEGORY_SERVICE)

    if (pending != null) {
      builder.setContentIntent(pending)
    }
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
      builder.setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE)
    }
    return builder.build()
  }

  companion object {
    private const val CHANNEL_ID = "tachi_tailnet_keepalive"
    private const val NOTIFICATION_ID = 8787
    private const val ACTION_START = "dev.tachi.tailnet.KEEP_ALIVE_START"
    private const val ACTION_STOP = "dev.tachi.tailnet.KEEP_ALIVE_STOP"

    private val running = AtomicBoolean(false)

    fun isRunning(): Boolean = running.get()

    fun start(ctx: Context): Boolean {
      val intent = Intent(ctx, TailnetKeepAliveService::class.java).setAction(ACTION_START)
      return try {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
          ctx.startForegroundService(intent)
        } else {
          ctx.startService(intent)
        }
        true
      } catch (_: Throwable) {
        running.set(false)
        false
      }
    }

    fun stop(ctx: Context) {
      running.set(false)
      try {
        ctx.stopService(Intent(ctx, TailnetKeepAliveService::class.java))
      } catch (_: Throwable) {
        // Already stopped
      }
    }
  }
}
