package dev.droiddrop.app

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.content.ComponentName
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.nfc.NfcAdapter
import android.nfc.cardemulation.CardEmulation
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.text.format.DateUtils
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.consumeWindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.droiddrop.core.Exchange
import dev.droiddrop.core.Refused
import dev.droiddrop.core.WebShare
import kotlin.concurrent.thread

class MainActivity : ComponentActivity() {
    private var allFiles by mutableStateOf(false)
    private var folder by mutableStateOf("")
    private var background by mutableStateOf(true)
    private var nearby by mutableStateOf(false)
    private var files by mutableStateOf(false)
    private var nfc by mutableStateOf(Nfc.NONE)
    private var sendTo: String? = null // the guest a file picker was opened for
    private val pickFiles = registerForActivityResult(ActivityResultContracts.OpenMultipleDocuments()) { uris ->
        val guest = sendTo
        sendTo = null
        if (uris.isNotEmpty()) prepare(uris, null, guest)
    }
    private val askHotspot = registerForActivityResult(ActivityResultContracts.RequestMultiplePermissions()) {
        NearbyService.hotspot(true) // explains itself if refused
    }
    private val askNotifications = registerForActivityResult(ActivityResultContracts.RequestPermission()) {}

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        if (Build.VERSION.SDK_INT >= 33 && savedInstanceState == null) {
            askNotifications.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
        ReceiverService.refreshMacs(this)
        if (savedInstanceState == null) {
            SharedFiles.clearCopies(this)
            handle(intent)
        } else {
            nearby = savedInstanceState.getBoolean("nearby")
            files = savedInstanceState.getBoolean("files")
        }
        val actions = NearbyActions(
            back = { nearby = false },
            choose = { sendTo = null; pickFiles.launch(arrayOf("*/*")) },
            tapGuest = { g ->
                if (NearbyState.chosen.isNotEmpty()) NearbyService.send(g.id, NearbyState.chosen)
                else { sendTo = g.id; pickFiles.launch(arrayOf("*/*")) }
            },
            hotspot = ::hotspot,
            stop = { NearbyService.stop(this); NearbyState.chosen = emptyList(); nearby = false },
        )
        val fileActions = FilesActions(
            openAccess = ::openFileAccess,
            sendToMac = { MacFiles.sendPaths(this, it, ::say) },
            getFromMac = { MacFiles.get(it, ::say) },
            pair = { files = false; ReceiverService.send(this, ReceiverService.ACTION_PAIR) },
        )
        setContent {
            LaunchedEffect(NearbyState.on) { quietNfc(NearbyState.on) }
            AppTheme {
                BackHandler(nearby) { nearby = false }
                if (nearby) NearbyScreen(nfc, actions)
                else Home(files, { files = it }) {
                    if (files) FilesScreen(MacFiles.phone, MacFiles.mac, allFiles, fileActions)
                    else Screen(allFiles, folder, background, ::openFileAccess, ::openBackground, ::openNearby)
                }
            }
        }
    }

    override fun onSaveInstanceState(out: Bundle) {
        super.onSaveInstanceState(out)
        out.putBoolean("nearby", nearby)
        out.putBoolean("files", files)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handle(intent)
    }

    private fun handle(intent: Intent) {
        if (intent.action == SHOW_NEARBY) return openNearby()
        val uris = SharedFiles.uris(intent)
        val text = if (uris.isEmpty()) SharedFiles.text(intent) else null
        if (uris.isEmpty() && text == null) return
        if (intent.component?.className?.endsWith(".SendToMac") == true) return sendToMac(uris, text)
        openNearby()
        prepare(uris, text, null)
    }

    private fun say(text: String) = Toast.makeText(this, text, Toast.LENGTH_LONG).show()

    private fun sendToMac(uris: List<Uri>, text: WebShare.Item?) {
        nearby = false
        files = true
        if (!UiState.running) ReceiverService.send(this)
        thread {
            val items = SharedFiles.items(this, uris) + listOfNotNull(text)
            val now = System.currentTimeMillis() / 1000
            // The app may have been started by this very share, so give receiving a moment.
            for (i in 1..30) { if (ReceiverService.exchange != null) break; Thread.sleep(100) }
            val problem = try {
                MacFiles.send(this, items.map { Exchange.Offer(WebShare.fileName(it.name), it.size, now, it.open) })
                if (items.size < uris.size) "${fileCount(uris.size - items.size)} could not be read" else null
            } catch (e: Refused) { e.message }
            if (problem != null) runOnUiThread { say(problem) }
        }
    }

    private fun openNearby() {
        nearby = true
        if (!NearbyState.on) NearbyService.start(this)
    }

    /** Gets files ready in the background, then sends them or keeps them for a tap on a name. */
    private fun prepare(uris: List<Uri>, text: WebShare.Item?, guest: String?) {
        NearbyState.preparing = true
        thread {
            val items = SharedFiles.items(this, uris) + listOfNotNull(text)
            runOnUiThread {
                NearbyState.preparing = false
                NearbyState.problem = if (items.size < uris.size) "${fileCount(uris.size - items.size)} could not be read." else null
                if (guest != null) NearbyService.send(guest, items) else NearbyState.chosen = items
            }
        }
    }

    private fun hotspot(on: Boolean) {
        val needed = if (Build.VERSION.SDK_INT >= 33) arrayOf(Manifest.permission.NEARBY_WIFI_DEVICES)
            else arrayOf(Manifest.permission.ACCESS_FINE_LOCATION, Manifest.permission.ACCESS_COARSE_LOCATION)
        if (on && checkSelfPermission(needed[0]) != PackageManager.PERMISSION_GRANTED) askHotspot.launch(needed)
        else NearbyService.hotspot(on)
    }

    /** While this app is on screen, a touching iPhone gets our link and not a payment card. */
    private fun preferLinkTag(on: Boolean) {
        val adapter = NfcAdapter.getDefaultAdapter(this)
        nfc = when {
            adapter == null || !packageManager.hasSystemFeature(PackageManager.FEATURE_NFC_HOST_CARD_EMULATION) -> Nfc.NONE
            adapter.isEnabled -> Nfc.ON
            else -> Nfc.OFF
        }
        if (nfc != Nfc.ON) return
        runCatching {
            val cards = CardEmulation.getInstance(adapter)
            if (on) cards.setPreferredService(this, ComponentName(this, LinkTagService::class.java)) else cards.unsetPreferredService(this)
        }
    }

    /**
     * While sharing, stops this phone from looking for cards. Otherwise the two phones each look for
     * the other, and either may take it for a payment terminal and open its cards. Android 15 and
     * later allow this; the names are looked up because the app is built for Android 14.
     */
    private fun quietNfc(on: Boolean) {
        if (Build.VERSION.SDK_INT < 35) return
        runCatching {
            val adapter = NfcAdapter.getDefaultAdapter(this) ?: return
            val type = NfcAdapter::class.java
            if (on) {
                val readNothing = type.getField("FLAG_READER_DISABLE").getInt(null)
                val listen = type.getField("FLAG_LISTEN_KEEP").getInt(null)
                type.getMethod("setDiscoveryTechnology", Activity::class.java, Int::class.java, Int::class.java).invoke(adapter, this, readNothing, listen)
            } else {
                type.getMethod("resetDiscoveryTechnology", Activity::class.java).invoke(adapter, this)
            }
        }
    }

    override fun onPause() {
        preferLinkTag(false)
        super.onPause()
    }

    override fun onResume() {
        super.onResume()
        allFiles = hasAllFilesAccess() // may have changed in Settings
        preferLinkTag(true)
        if (NearbyState.on) quietNfc(true) // Android forgets this whenever the app leaves the screen
        background = ignoresBatteryLimits(this)
        ReceiverService.resume(this)
        folder = destination(this).path.replace("/storage/emulated/0/", "")
        UiState.folder = folder
        ReceiverService.loadPause(this)
    }

    @SuppressLint("BatteryLife")
    private fun openBackground() {
        val ask = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:$packageName"))
        runCatching { startActivity(ask) }
            .onFailure { runCatching { startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)) } }
    }

    private fun openFileAccess() {
        val own = Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION, Uri.parse("package:$packageName"))
        runCatching { startActivity(own) }
            .onFailure { startActivity(Intent(Settings.ACTION_MANAGE_ALL_FILES_ACCESS_PERMISSION)) }
    }

    companion object { const val SHOW_NEARBY = "dev.droiddrop.app.SHOW_NEARBY" }
}

@Composable
private fun AppTheme(content: @Composable () -> Unit) {
    val dark = isSystemInDarkTheme()
    val colors = when {
        Build.VERSION.SDK_INT >= 31 && dark -> dynamicDarkColorScheme(LocalContext.current)
        Build.VERSION.SDK_INT >= 31 -> dynamicLightColorScheme(LocalContext.current)
        dark -> darkColorScheme()
        else -> lightColorScheme()
    }
    MaterialTheme(colors, content = content)
}

@Composable
fun Home(files: Boolean, show: (Boolean) -> Unit, content: @Composable () -> Unit) {
    Scaffold(bottomBar = {
        NavigationBar {
            NavigationBarItem(!files, { show(false) }, { Icon(painterResource(R.drawable.ic_home), null) }, label = { Text("Home") })
            NavigationBarItem(files, { show(true) }, { Icon(painterResource(R.drawable.ic_folder), null) }, label = { Text("Files") })
        }
    }) { pad -> Box(Modifier.padding(pad).consumeWindowInsets(pad)) { content() } }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun Screen(allFiles: Boolean, folder: String, background: Boolean, openFileAccess: () -> Unit, openBackground: () -> Unit, openNearby: () -> Unit) {
    val s = UiState
    Scaffold(topBar = { TopAppBar(title = { Text("DroidDrop") }) }) { pad ->
        LazyColumn(
            Modifier.fillMaxSize().padding(pad),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            item { ReceiveCard() }
            item {
                Section {
                    Text("Share with iPhone", style = MaterialTheme.typography.titleMedium)
                    Text("Send to and receive from an iPhone nearby. The other person installs nothing.")
                    Button(openNearby) { Text(if (NearbyState.on) "Open sharing" else "Start sharing") }
                }
            }
            if (!allFiles) item { AccessCard(openFileAccess) }
            if (!background || UiState.paused != null) item { BackgroundCard(background, openBackground) }
            item { MacsCard() }
            if (s.running && s.addresses.none { it.link != Link.WIFI }) item { HotspotCard() }
            item {
                Section {
                    Text("Files are saved in", style = MaterialTheme.typography.titleMedium)
                    Text(folder)
                    if (allFiles) Hint("You can choose another folder on your computer.")
                }
            }
            if (s.problems.isNotEmpty()) {
                item { Text("Files not saved", style = MaterialTheme.typography.titleMedium) }
                items(s.problems) { Text(it, style = MaterialTheme.typography.bodySmall) }
            }
            item {
                val context = LocalContext.current
                Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
                    TextButton({ runCatching { context.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse("https://ko-fi.com/saosotheara"))) } }) {
                        Text("Support DroidDrop on Ko-fi")
                    }
                }
            }
        }
    }
}

/** The state of things at a glance: off, waiting, receiving, or done. */
@Composable
private fun ReceiveCard() {
    val context = LocalContext.current
    val s = UiState
    val receiving = s.running && s.connections > 0
    // Wi-Fi is slower once the screen is off, as the phone saves power between packets.
    val view = LocalView.current
    DisposableEffect(receiving) {
        view.keepScreenOn = receiving
        onDispose { view.keepScreenOn = false }
    }
    val colors = MaterialTheme.colorScheme
    Card(
        Modifier.fillMaxWidth(),
        colors = CardDefaults.cardColors(if (s.running) colors.primaryContainer else colors.surfaceContainerHighest),
    ) {
        Column(Modifier.padding(20.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) {
                    Text(
                        when {
                            !s.running -> "Receiving is off"
                            receiving -> "Receiving"
                            s.addresses.isEmpty() -> "Not connected"
                            else -> "Ready to receive"
                        },
                        style = MaterialTheme.typography.headlineSmall,
                    )
                    Text(
                        when {
                            !s.running -> "Turn it on to receive files over Wi-Fi"
                            s.addresses.isEmpty() -> "Join the same Wi-Fi as your computer, or turn on this phone's hotspot"
                            else -> s.addresses.joinToString("\n") { "${it.link.label}: ${it.ip}:${s.port}" }
                        },
                        style = MaterialTheme.typography.bodyMedium,
                    )
                }
                Switch(
                    s.running,
                    { on -> ReceiverService.send(context, if (on) null else ReceiverService.ACTION_STOP) },
                    Modifier.semantics { contentDescription = "Receive over Wi-Fi" },
                )
            }
            if (s.running && (receiving || s.files > 0)) {
                if (receiving) LinearProgressIndicator(Modifier.fillMaxWidth())
                Row(Modifier.fillMaxWidth()) {
                    Stat("Files", "${s.files}", Modifier.weight(1f))
                    Stat("Received", formatBytes(s.bytes), Modifier.weight(1f))
                    if (receiving) Stat("Speed", "${formatBytes(s.bytesPerSecond)}/s", Modifier.weight(1f))
                }
                if (receiving && s.arriving.isNotEmpty()) {
                    val n = s.arriving.size
                    val what = if (n == 1) "1 file" else "$n files"
                    Text(
                        "Receiving $what" + if (s.arrivingOver > n) " over ${s.arrivingOver} connections" else if (n > 1) " at once" else "",
                        style = MaterialTheme.typography.labelMedium,
                    )
                    s.arriving.forEach { Text(it, maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.bodySmall) }
                } else if (s.lastFile.isNotEmpty()) {
                    Text("Last: ${s.lastFile}", maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.bodySmall)
                }
            }
            s.error?.let { Text(it, color = colors.error) }
        }
    }
}

@Composable
private fun Stat(label: String, value: String, modifier: Modifier) {
    Column(modifier) {
        Text(value, style = MaterialTheme.typography.titleMedium, maxLines = 1)
        Text(label, style = MaterialTheme.typography.labelMedium)
    }
}

@Composable
private fun AccessCard(openFileAccess: () -> Unit) {
    Section {
        Text("Allow access to all files", style = MaterialTheme.typography.titleMedium)
        Text("Needed to save in Download/DroidDrop or a folder you choose on your computer. Without it, files stay in this app's own folder.")
        Button(openFileAccess) { Text("Open settings") }
    }
}

@Composable
private fun BackgroundCard(allowed: Boolean, open: () -> Unit) {
    val context = LocalContext.current
    Section {
        val p = UiState.paused
        Text(if (p == null) "Stay connected in the background" else "Your phone paused DroidDrop", style = MaterialTheme.typography.titleMedium)
        if (p != null) {
            val since = DateUtils.formatDateTime(context, p.at, DateUtils.FORMAT_SHOW_TIME or DateUtils.FORMAT_SHOW_DATE or DateUtils.FORMAT_ABBREV_ALL)
            Text("It could not run for ${if (p.minutes == 1L) "a minute" else "${p.minutes} minutes"} from $since. Meanwhile your computer could not connect.")
        } else {
            Text("Your phone may pause DroidDrop to save battery. Then your computer cannot connect until you open the app.")
        }
        if (!allowed) Button(open) { Text("Allow in background") }
        if (Build.MANUFACTURER.lowercase() in CLOSES_APPS) {
            Text("${Build.MANUFACTURER} phones have a setting of their own that cuts apps off:")
            // Checked on a OnePlus with Android 17: "Smart mode" closes the network 5 seconds after leaving the app.
            Text("1. Tap App settings, then Battery usage.")
            Text("2. Choose Allow background activity instead of Smart mode, and tap Allow when asked.")
            Hint("If it still pauses, also allow auto launch, and lock DroidDrop in your recent apps.")
            OutlinedButton({
                val page = Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:${context.packageName}"))
                runCatching { context.startActivity(page) }
            }) { Text("App settings") }
        }
        if (p != null) TextButton({ ReceiverService.clearPause(context) }) { Text("I have done this") }
    }
}

// These have their own battery savers on top of Android's.
private val CLOSES_APPS = setOf("oneplus", "oppo", "realme", "vivo", "iqoo", "xiaomi", "redmi", "huawei", "honor")

@Composable
private fun HotspotCard() {
    val context = LocalContext.current
    Section {
        Text("Faster with this phone's hotspot", style = MaterialTheme.typography.titleMedium)
        Text("Turn on the hotspot, set its band to 5 GHz, and connect your computer to it. Files then skip the router.")
        Hint("Your computer's internet will use this phone's mobile data.")
        OutlinedButton({
            // This screen has no public name, so fall back to the settings page above it.
            runCatching { context.startActivity(Intent("android.settings.TETHER_SETTINGS")) }
                .onFailure { runCatching { context.startActivity(Intent(Settings.ACTION_WIRELESS_SETTINGS)) } }
        }) { Text("Hotspot settings") }
    }
}

@Composable
private fun MacsCard() {
    val context = LocalContext.current
    val s = UiState
    Section {
        Text("Paired computers", style = MaterialTheme.typography.titleMedium)
        s.macs.forEach { mac ->
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) {
                    Text(mac.name, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    Hint(if (s.links.any { it.key == mac.tokenHash && it.connected }) "Connected" else "Not connected. Open DroidDrop on the computer.")
                }
                TextButton({
                    ReceiverService.macs(context).remove(mac)
                    ReceiverService.exchange?.forget(mac.tokenHash)
                    ReceiverService.refreshMacs(context)
                }) { Text("Remove") }
            }
        }
        val code = s.code
        if (code != null) {
            Text("Enter this code in DroidDrop on your computer")
            Text(
                code.text.chunked(4).joinToString("-"),
                style = MaterialTheme.typography.displaySmall,
                fontFamily = FontFamily.Monospace,
            )
            Hint("Works once, for five minutes.")
            OutlinedButton({ ReceiverService.send(context, ReceiverService.ACTION_CANCEL_PAIR) }) { Text("Cancel") }
        } else if (s.macs.isEmpty()) {
            Text("Pair your computer once, and it can send files here.")
            Button({ ReceiverService.send(context, ReceiverService.ACTION_PAIR) }) { Text("Pair a computer") }
        } else {
            OutlinedButton({ ReceiverService.send(context, ReceiverService.ACTION_PAIR) }) { Text("Pair another computer") }
        }
    }
}

@Composable
fun Hint(text: String) =
    Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)

@Composable
fun Section(content: @Composable () -> Unit) {
    Card(Modifier.fillMaxWidth()) {
        Column(Modifier.padding(20.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) { content() }
    }
}
