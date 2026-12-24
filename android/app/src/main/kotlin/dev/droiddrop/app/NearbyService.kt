package dev.droiddrop.app

import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.media.MediaScannerConnection
import android.net.wifi.WifiManager
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.PowerManager
import android.os.SystemClock
import android.provider.Settings
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat
import dev.droiddrop.core.NdefTag
import dev.droiddrop.core.WebShare
import java.io.File

/** What the sharing screen shows. Written on the main thread. */
object NearbyState {
    var on by mutableStateOf(false)
    var link by mutableStateOf<String?>(null)
    var hotspot by mutableStateOf<Hotspot?>(null)
    var startingHotspot by mutableStateOf(false)
    var problem by mutableStateOf<String?>(null)
    var guests by mutableStateOf<List<WebShare.GuestInfo>>(emptyList())
    /** Files chosen, waiting for a tap on the person they are for. */
    var chosen by mutableStateOf<List<WebShare.Item>>(emptyList())
    var preparing by mutableStateOf(false)
    /** A phone that touched this one has read the link. */
    var touched by mutableStateOf(false)
    /** The sharing screen is in view, so it asks questions itself and no notification has to. */
    var inView = false
    val received = mutableStateListOf<String>()
}

data class Hotspot(val name: String, val password: String) {
    /** The text a phone camera understands as "join this Wi-Fi". */
    val code: String get() = "WIFI:T:WPA;S:${escape(name)};P:${escape(password)};;"

    private fun escape(s: String) = s.replace(Regex("""([\;,:"])"""), """\\$1""")
}

/** Runs the web page for iPhones, and the temporary hotspot, until sharing is turned off. */
class NearbyService : Service() {
    private val main = Handler(Looper.getMainLooper())
    private var web: WebShare? = null
    private var reservation: WifiManager.LocalOnlyHotspotReservation? = null
    private var wake: PowerManager.WakeLock? = null
    private var lastUse = 0L
    private var shown = ""
    private val asked = HashSet<String>()

    private val tick = object : Runnable {
        override fun run() {
            refresh()
            if (SystemClock.elapsedRealtime() - lastUse > IDLE_MS) return stopSelf()
            main.postDelayed(this, 1000)
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val guest = intent?.getStringExtra(GUEST)
        when (intent?.action) {
            STOP -> { stopSelf(); return START_NOT_STICKY }
            ALLOW, DECLINE -> if (guest != null) web?.answer(guest, intent.action == ALLOW)
        }
        if (web == null) {
            if (intent?.action != START) { stopSelf(); return START_NOT_STICKY }
            channels()
            try {
                startForeground(NOTIFICATION, notification(), ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE)
                begin()
            } catch (e: Exception) {
                NearbyState.problem = "Could not start sharing: ${e.message}"
                stopSelf()
            }
        }
        return START_NOT_STICKY
    }

    private fun begin() {
        val name = Settings.Global.getString(contentResolver, Settings.Global.DEVICE_NAME) ?: Build.MODEL
        web = WebShare(name, { destination(this) }, object : WebShare.Events {
            override fun onChange() { main.post { refresh() } }
            override fun onFile(guest: String, file: File) {
                if (hasAllFilesAccess()) MediaScannerConnection.scanFile(applicationContext, arrayOf(file.path), null, null)
                main.post { NearbyState.received.add(0, "${file.name}, from $guest") }
            }
        }).apply { start() }
        current = this
        wake = getSystemService(PowerManager::class.java)
            .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "droiddrop:share").apply { setReferenceCounted(false) }
        lastUse = SystemClock.elapsedRealtime()
        NearbyState.problem = null
        NearbyState.received.clear()
        NearbyState.on = true
        main.post(tick)
    }

    private fun refresh() {
        val w = web ?: return
        val guests = w.guests()
        NearbyState.guests = guests
        if (guests.any { it.online }) lastUse = SystemClock.elapsedRealtime()

        val all = localAddresses(this)
        val order = if (reservation != null) listOf(Link.HOTSPOT) else listOf(Link.WIFI, Link.HOTSPOT, Link.USB)
        val link = order.firstNotNullOfOrNull { l -> all.firstOrNull { it.link == l } }?.let { w.link(it.ip) }
        if (link != NearbyState.link || (link != null && LinkTagService.tag == null)) {
            NearbyState.link = link
            LinkTagService.tag = link?.let(::NdefTag)
            NearbyState.touched = false
        }

        val busy = guests.any { it.sending || it.receiving }
        wake?.let { if (busy && !it.isHeld) it.acquire(3 * 60 * 60_000L) else if (!busy && it.isHeld) it.release() }

        for (g in guests) {
            if (g.permission != WebShare.Permission.ASKING || NearbyState.inView) {
                if (asked.remove(g.id)) manager().cancel(g.id, REQUEST)
            } else if (asked.add(g.id)) {
                manager().notify(g.id, REQUEST, question(g))
            }
        }
        val text = notificationText()
        if (text != shown) { shown = text; manager().notify(NOTIFICATION, notification()) }
    }

    /** Makes a Wi-Fi network just for this, for when there is no shared one. It has no internet. */
    @SuppressLint("MissingPermission") // the screen asks for it first
    private fun startHotspot() {
        if (reservation != null || NearbyState.startingHotspot) return
        NearbyState.startingHotspot = true
        NearbyState.problem = null
        val failed = { why: String -> NearbyState.startingHotspot = false; NearbyState.problem = why }
        try {
            getSystemService(WifiManager::class.java).startLocalOnlyHotspot(object : WifiManager.LocalOnlyHotspotCallback() {
                override fun onStarted(r: WifiManager.LocalOnlyHotspotReservation) {
                    NearbyState.startingHotspot = false
                    if (web == null) return r.close()
                    reservation = r
                    val c = r.softApConfiguration
                    @Suppress("DEPRECATION") // the replacement needs Android 13
                    NearbyState.hotspot = Hotspot(c.ssid ?: "", c.passphrase ?: "")
                    refresh()
                }
                override fun onStopped() { endHotspot() }
                override fun onFailed(reason: Int) = failed(
                    if (reason == ERROR_INCOMPATIBLE_MODE) "Turn off this phone's own hotspot first, or connect the iPhone to it."
                    else "This phone could not start a temporary hotspot. Turn on its normal hotspot instead.")
            }, main)
        } catch (e: SecurityException) {
            failed("Allow the permission to start a temporary hotspot. On Android 12 and older, Location must be on too.")
        } catch (e: IllegalStateException) {
            failed("A hotspot is already starting. Try again in a moment.")
        }
    }

    private fun endHotspot() {
        reservation?.close()
        reservation = null
        NearbyState.hotspot = null
        refresh()
    }

    override fun onDestroy() {
        main.removeCallbacks(tick)
        current = null
        LinkTagService.tag = null
        web?.stop()
        web = null
        endHotspot()
        asked.forEach { manager().cancel(it, REQUEST) }
        wake?.let { if (it.isHeld) it.release() }
        NearbyState.on = false
        NearbyState.link = null
        NearbyState.startingHotspot = false
        NearbyState.guests = emptyList()
        super.onDestroy()
    }

    // --- Notifications

    private fun manager() = getSystemService(NotificationManager::class.java)

    private fun channels() {
        manager().createNotificationChannel(NotificationChannel(CHANNEL, "Sharing with iPhone", NotificationManager.IMPORTANCE_LOW))
        manager().createNotificationChannel(NotificationChannel(REQUESTS, "Someone wants to send files", NotificationManager.IMPORTANCE_HIGH))
    }

    private fun notificationText(): String {
        val n = NearbyState.guests.count { it.online }
        return when (n) { 0 -> "Waiting for someone to connect"; 1 -> "1 person connected"; else -> "$n people connected" }
    }

    private fun open() = PendingIntent.getActivity(this, 10,
        Intent(this, MainActivity::class.java).setAction(MainActivity.SHOW_NEARBY), PendingIntent.FLAG_IMMUTABLE)

    private fun action(label: String, action: String, guest: String?): Notification.Action {
        val i = intent(this, action).putExtra(GUEST, guest)
        // The code keeps the buttons of different guests apart.
        val p = PendingIntent.getService(this, (action + guest).hashCode(), i, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        return Notification.Action.Builder(null, label, p).build()
    }

    private fun notification(): Notification = Notification.Builder(this, CHANNEL)
        .setSmallIcon(R.drawable.ic_notification)
        .setContentTitle("Sharing with iPhone")
        .setContentText(notificationText())
        .setContentIntent(open())
        .setOngoing(true)
        .setOnlyAlertOnce(true)
        .addAction(action("Stop", STOP, null))
        .build()

    private fun question(g: WebShare.GuestInfo): Notification = Notification.Builder(this, REQUESTS)
        .setSmallIcon(R.drawable.ic_notification)
        .setContentTitle("${g.name} wants to send you files")
        .setContentText("${fileCount(g.askedFiles)}, ${formatBytes(g.askedBytes)}")
        .setContentIntent(open())
        .addAction(action("Accept", ALLOW, g.id))
        .addAction(action("Decline", DECLINE, g.id))
        .build()

    companion object {
        private const val CHANNEL = "nearby"
        private const val REQUESTS = "requests"
        private const val NOTIFICATION = 2
        private const val REQUEST = 3
        private const val GUEST = "guest"
        private const val START = "start"
        private const val STOP = "stop"
        private const val ALLOW = "allow"
        private const val DECLINE = "decline"
        private const val IDLE_MS = 15 * 60_000L

        @SuppressLint("StaticFieldLeak") // cleared in onDestroy
        private var current: NearbyService? = null

        private fun intent(context: Context, action: String) = Intent(context, NearbyService::class.java).setAction(action)

        fun start(context: Context) = ContextCompat.startForegroundService(context, intent(context, START))
        fun stop(context: Context) { context.stopService(intent(context, STOP)) }
        fun send(guest: String, items: List<WebShare.Item>) { current?.web?.send(guest, items) }
        fun answer(guest: String, allow: Boolean) { current?.web?.answer(guest, allow) }
        fun remove(guest: String) { current?.web?.remove(guest) }
        fun hotspot(on: Boolean) { current?.run { if (on) startHotspot() else endHotspot() } }
    }
}

fun fileCount(n: Int) = if (n == 1) "1 file" else "$n files"
