package dev.droiddrop.app

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.media.MediaScannerConnection
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.net.wifi.WifiManager
import android.os.Build
import android.os.Environment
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
import dev.droiddrop.core.Exchange
import dev.droiddrop.core.Identity
import dev.droiddrop.core.PairedMacs
import dev.droiddrop.core.Pairing
import dev.droiddrop.core.Places
import dev.droiddrop.core.Receiver
import java.io.File
import java.net.Inet4Address
import java.net.NetworkInterface
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.atomic.AtomicLong

/** What the screen shows. The service writes it on the main thread. */
object UiState {
    var running by mutableStateOf(false)
    var error by mutableStateOf<String?>(null)
    var addresses by mutableStateOf<List<Address>>(emptyList())
    var port by mutableStateOf(Receiver.PORT)
    var code by mutableStateOf<Pairing.Code?>(null)
    var connections by mutableStateOf(0)
    var files by mutableStateOf(0L)
    var bytes by mutableStateOf(0L)
    var bytesPerSecond by mutableStateOf(0L)
    var lastFile by mutableStateOf("")
    /** Names of the files arriving now, and over how many connections. */
    var arriving by mutableStateOf(emptyList<String>())
    var arrivingOver by mutableStateOf(0)
    val problems = mutableStateListOf<String>()
    val macs = mutableStateListOf<PairedMacs.PairedMac>()
    var links by mutableStateOf<List<Exchange.MacInfo>>(emptyList())
    var folder by mutableStateOf("")
    /** When and for how long the phone last stopped this app in the background. */
    var paused by mutableStateOf<Pause?>(null)
}

data class Pause(val at: Long, val minutes: Long)

/** Where a computer can reach this phone. */
data class Address(val link: Link, val ip: String)

enum class Link(val label: String) { WIFI("Wi-Fi"), HOTSPOT("Hotspot"), USB("USB tethering") }

/**
 * Finds the phone's addresses on local networks. Android has no public API for
 * the hotspot's own address, so this goes through the network interfaces and
 * leaves out mobile data and VPNs.
 */
fun localAddresses(context: Context): List<Address> {
    val cm = context.getSystemService(ConnectivityManager::class.java)
    val wifi = HashSet<String>()
    val other = HashSet<String>()
    @Suppress("DEPRECATION") // the replacement is a callback for each kind of network
    for (n in cm.allNetworks) {
        val name = cm.getLinkProperties(n)?.interfaceName ?: continue
        val caps = cm.getNetworkCapabilities(n) ?: continue
        val isVpn = caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)
        if (caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) && !isVpn) wifi += name else other += name
    }
    return runCatching { NetworkInterface.getNetworkInterfaces().toList() }.getOrDefault(emptyList())
        .filter { i -> i.name !in other && MOBILE_OR_VPN.none { it in i.name } && runCatching { i.isUp && !i.isLoopback }.getOrDefault(false) }
        .flatMap { i ->
            val link = when {
                i.name in wifi -> Link.WIFI
                USB_TETHER.any { i.name.startsWith(it) } -> Link.USB
                else -> Link.HOTSPOT
            }
            i.inetAddresses.toList().filter { it is Inet4Address && it.isSiteLocalAddress }
                .mapNotNull { a -> a.hostAddress?.let { Address(link, it) } }
        }.sortedBy { it.link }
}

private val MOBILE_OR_VPN = listOf("rmnet", "ccmni", "pdp", "tun", "ppp", "dummy", "p2p", "wg")
private val USB_TETHER = listOf("rndis", "ncm", "usb")

/** Without this, Android may cut the app off from the network, or not let it start by itself. */
fun ignoresBatteryLimits(context: Context): Boolean =
    context.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(context.packageName)

fun hasAllFilesAccess(): Boolean = Environment.isExternalStorageManager()

/** Download/DroidDrop when allowed, otherwise the app's own folder. */
fun destination(context: Context): File {
    val dir = if (hasAllFilesAccess()) {
        File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "DroidDrop")
    } else {
        File(context.getExternalFilesDir(null) ?: context.filesDir, "DroidDrop")
    }
    return dir.apply { mkdirs() }
}

/** The computer may pick any folder in shared storage once "All files access" is on. */
fun places(context: Context) =
    Places(destination(context), if (hasAllFilesAccess()) Environment.getExternalStorageDirectory() else null)

/** Keeps receiving while the app is in the background or the screen is off. */
class ReceiverService : Service() {
    private val main = Handler(Looper.getMainLooper())
    private val bytes = AtomicLong()
    private val files = AtomicLong()
    @Volatile private var lastFile = ""
    private val arriving = java.util.concurrent.ConcurrentHashMap<Any, String>()
    @Volatile private var connections = 0
    private var shownBytes = 0L
    @Volatile private var lastBytes = -10_000L
    private var shownText = ""
    private val toScan = ConcurrentLinkedQueue<String>()
    private var receiver: Receiver? = null
    private var wake: PowerManager.WakeLock? = null
    private var wifi: WifiManager.WifiLock? = null
    private var multicast: WifiManager.MulticastLock? = null

    // Copies the counters to the screen twice a second, rather than once per
    // file, which would swamp the main thread when there are many small ones.
    private val tick = object : Runnable {
        private var ticks = 0
        private var nextLook = 0L
        private var last = 0L
        override fun run() {
            val now = bytes.get()
            UiState.bytesPerSecond = (UiState.bytesPerSecond + (now - shownBytes) * 2) / 2
            shownBytes = now
            UiState.bytes = now
            UiState.files = files.get()
            UiState.lastFile = lastFile
            val paths = if (moving()) arriving.values.toList() else emptyList()
            UiState.arrivingOver = paths.size
            UiState.arriving = paths.distinct().map { it.substringAfterLast('/') }.sorted()
            UiState.connections = if (moving()) connections else 0
            UiState.code = receiver?.pairing?.current()
            UiState.links = exchange?.macs().orEmpty()
            // This clock stands still while the whole phone sleeps, which is fine. A
            // jump means the phone was awake and kept only this app from running.
            val awake = SystemClock.uptimeMillis()
            if (last > 0 && awake - last > 30_000) {
                val p = Pause(System.currentTimeMillis() - (awake - last), (awake - last + 59_999) / 60_000)
                prefs(this@ReceiverService).edit().putLong("pausedAt", p.at).putLong("pausedMinutes", p.minutes).apply()
                UiState.paused = p
            }
            last = awake
            holdLocks(moving())
            if (SystemClock.elapsedRealtime() >= nextLook) {
                nextLook = SystemClock.elapsedRealtime() + 3000
                UiState.addresses = localAddresses(this@ReceiverService)
            }
            if (++ticks % 4 == 0) {
                val text = notificationText()
                if (text != shownText) { // re-posting the same text wakes up half the system
                    shownText = text
                    notifications().notify(NOTIFICATION, notification())
                }
                scanNew()
            }
            main.postDelayed(this, if (moving() || UiState.code != null || toScan.isNotEmpty()) 500 else 1500)
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            stopSelf()
            return START_NOT_STICKY
        }
        try {
            startForeground(NOTIFICATION, notification(), ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE)
        } catch (e: IllegalStateException) {
            // Android refuses this when it restarts us in the background and the
            // app is not exempt from battery limits. Opening the app starts it.
            stopSelf()
            return START_NOT_STICKY
        }
        if (receiver == null) begin()
        when (intent?.action) {
            ACTION_PAIR -> UiState.code = receiver?.pairing?.open()
            ACTION_CANCEL_PAIR -> { receiver?.pairing?.close(); UiState.code = null }
        }
        // If Android closes the app to free memory, it starts this again later.
        return START_STICKY
    }

    private fun begin() {
        notifications()
        val macs = macs(this)
        try {
            val identity = Identity.loadOrCreate(File(noBackupFilesDir, "identity"))
            val x = Exchange()
            val r = Receiver(phoneName(), identity, macs, Pairing(identity.fingerprint), { places(this) }, events, x)
            UiState.port = r.start()
            receiver = r
            exchange = x
        } catch (e: Exception) {
            UiState.error = "Could not start: ${e.message}"
            stopSelf()
            return
        }
        val wm = applicationContext.getSystemService(WifiManager::class.java)
        // Some phones drop broadcasts, which the computer uses to find us, without this.
        multicast = wm.createMulticastLock("droiddrop").apply { setReferenceCounted(false); acquire() }
        @Suppress("DEPRECATION") // the replacement only works while the app is on screen
        val mode = WifiManager.WIFI_MODE_FULL_HIGH_PERF
        wifi = wm.createWifiLock(mode, "droiddrop").apply { setReferenceCounted(false) }
        wake = getSystemService(PowerManager::class.java)
            .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "droiddrop:receive").apply { setReferenceCounted(false) }
        UiState.error = null
        UiState.running = true
        UiState.files = 0
        UiState.bytes = 0
        UiState.problems.clear()
        main.post(tick)
    }

    private val events = object : Receiver.Events {
        override fun onConnections(count: Int) { connections = count }
        override fun onBytes(count: Long) { bytes.addAndGet(count); lastBytes = SystemClock.elapsedRealtime() }
        override fun onFile(file: File) {
            files.incrementAndGet()
            lastFile = file.name
            toScan.add(file.path)
        }
        override fun onReceiving(connection: Any, path: String?) {
            if (path == null) arriving.remove(connection) else arriving[connection] = path
        }
        override fun onRefused(path: String, reason: String) {
            main.post {
                UiState.problems.add(0, "$path: $reason")
                while (UiState.problems.size > 50) UiState.problems.removeAt(UiState.problems.lastIndex)
            }
        }
        override fun onPaired(mac: String) {
            main.post { UiState.code = null; refreshMacs(this@ReceiverService) }
        }
    }

    /** Makes photos and videos show up in the gallery. In groups, as each call sets up a connection. */
    private fun scanNew() {
        val paths = generateSequence { toScan.poll() }.take(1000).toList()
        if (paths.isNotEmpty() && hasAllFilesAccess()) {
            MediaScannerConnection.scanFile(applicationContext, paths.toTypedArray(), null, null)
        }
    }

    private fun holdLocks(on: Boolean) {
        val w = wake ?: return
        if (on && !w.isHeld) { w.acquire(6 * 60 * 60_000L); wifi?.acquire() }
        if (!on && w.isHeld) { w.release(); wifi?.release() }
    }

    override fun onDestroy() {
        main.removeCallbacks(tick)
        receiver?.stop()
        receiver = null
        exchange = null
        UiState.links = emptyList()
        connections = 0
        while (toScan.isNotEmpty()) scanNew()
        holdLocks(false)
        multicast?.release()
        UiState.running = false
        UiState.addresses = emptyList()
        UiState.code = null
        UiState.connections = 0
        UiState.arriving = emptyList()
        UiState.arrivingOver = 0
        UiState.bytesPerSecond = 0
        super.onDestroy()
    }

    private fun phoneName() =
        Settings.Global.getString(contentResolver, Settings.Global.DEVICE_NAME) ?: Build.MODEL

    private fun notifications(): NotificationManager = getSystemService(NotificationManager::class.java)

    /** Whether files are on their way. A computer that is only connected does not count. */
    private fun moving() = SystemClock.elapsedRealtime() - lastBytes < 4000 || UiState.links.any { it.busy && it.connected }

    private fun notificationText() =
        if (moving()) "${files.get()} files, ${formatBytes(bytes.get())}" else if (UiState.links.any { it.connected }) "Connected to your computer" else "Waiting for your computer"

    private fun notification(): Notification {
        notifications().createNotificationChannel(
            NotificationChannel(CHANNEL, "Receiving files", NotificationManager.IMPORTANCE_LOW))
        val open = PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)
        val stop = PendingIntent.getService(this, 1, intent(this, ACTION_STOP), PendingIntent.FLAG_IMMUTABLE)
        val busy = moving()
        return Notification.Builder(this, CHANNEL)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(if (busy) "Transferring files" else "DroidDrop")
            .setContentText(notificationText())
            .setContentIntent(open)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .addAction(Notification.Action.Builder(null, "Stop", stop).build())
            .build()
    }

    companion object {
        private const val CHANNEL = "receive"
        private const val NOTIFICATION = 1
        const val ACTION_STOP = "stop"
        const val ACTION_PAIR = "pair"
        const val ACTION_CANCEL_PAIR = "cancel-pair"

        /** What this phone sends to, or asks of, its computers. Null while receiving is off. */
        @Volatile var exchange: Exchange? = null
            private set

        private var shared: PairedMacs? = null

        // One instance, so removing a computer on screen takes effect in the receiver at once.
        @Synchronized fun macs(context: Context): PairedMacs =
            shared ?: PairedMacs(File(context.noBackupFilesDir, "macs.json")).also { shared = it }

        fun refreshMacs(context: Context) {
            UiState.macs.clear()
            UiState.macs.addAll(macs(context).all())
        }

        private fun intent(context: Context, action: String?) =
            Intent(context, ReceiverService::class.java).setAction(action)

        fun loadPause(context: Context) {
            val p = prefs(context)
            val at = p.getLong("pausedAt", 0)
            // Old news does not help anybody.
            UiState.paused = if (System.currentTimeMillis() - at < 2 * 86_400_000L) Pause(at, p.getLong("pausedMinutes", 0)) else null
        }

        fun clearPause(context: Context) { prefs(context).edit().remove("pausedAt").apply(); UiState.paused = null }

        private fun prefs(context: Context) = context.getSharedPreferences("settings", Context.MODE_PRIVATE)

        /** Turns receiving on again when the app opens, if it was on before. */
        fun resume(context: Context) {
            if (UiState.running || !prefs(context).getBoolean("receive", false)) return
            runCatching { send(context) } // refused in rare cases when in the background
        }

        fun send(context: Context, action: String? = null) {
            if (action == null || action == ACTION_STOP) {
                prefs(context).edit().putBoolean("receive", action == null).apply()
            }
            if (action == ACTION_STOP) context.stopService(intent(context, null))
            else ContextCompat.startForegroundService(context, intent(context, action))
        }
    }
}

fun formatBytes(n: Long): String {
    var v = n.toDouble()
    val units = listOf("B", "KB", "MB", "GB", "TB")
    var i = 0
    while (v >= 1000 && i < units.lastIndex) { v /= 1000; i++ }
    return if (i == 0) "$n B" else "%.1f %s".format(v, units[i])
}
