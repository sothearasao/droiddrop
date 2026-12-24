package dev.droiddrop.app

import android.content.Context
import android.graphics.Bitmap
import android.media.ThumbnailUtils
import android.os.Environment
import android.text.format.DateUtils
import android.util.LruCache
import android.util.Size
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.Image
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Tab
import androidx.compose.material3.TabRow
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.droiddrop.core.Browse
import dev.droiddrop.core.Entry
import dev.droiddrop.core.Exchange
import dev.droiddrop.core.Refused
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File
import kotlin.concurrent.thread

enum class Sort(val label: String) { NAME("Name"), DATE("Newest first"), SIZE("Largest first") }

/** One side of the file browser. Used on the main thread; [load] runs on another. */
class Browser(private val post: (() -> Unit) -> Unit, private val load: (String) -> List<Entry>) {
    var path by mutableStateOf("")
    var entries by mutableStateOf<List<Entry>>(emptyList())
    var selected by mutableStateOf<Set<String>>(emptySet())
    var problem by mutableStateOf<String?>(null)
    var loading by mutableStateOf(false)
    var filter by mutableStateOf("")
    var sort by mutableStateOf(Sort.NAME)
    private var request = 0

    val shown: List<Entry> get() {
        val found = if (filter.isBlank()) entries else entries.filter { it.name.contains(filter.trim(), ignoreCase = true) }
        return when (sort) {
            Sort.NAME -> found
            Sort.DATE -> found.sortedWith(compareByDescending<Entry> { it.dir }.thenByDescending { it.mtime })
            Sort.SIZE -> found.sortedWith(compareByDescending<Entry> { it.dir }.thenByDescending { it.size })
        }
    }

    fun open(to: String) {
        val mine = ++request
        if (to != path) { entries = emptyList(); filter = "" }
        path = to
        selected = emptySet()
        problem = null
        loading = true
        thread {
            val result = runCatching { load(to) }
            post {
                if (mine != request) return@post // another folder was opened meanwhile
                loading = false
                result.onSuccess { entries = it }.onFailure { problem = (it as? Refused)?.message ?: "This folder cannot be opened" }
            }
        }
    }

    fun join(name: String) = if (path.isEmpty()) name else "$path/$name"
    fun up() = open(path.substringBeforeLast('/', ""))
    fun toggle(name: String) { selected = if (name in selected) selected - name else selected + name }
}

class FilesActions(
    val openAccess: () -> Unit = {},
    val sendToMac: (List<String>) -> Unit = {},
    val getFromMac: (List<String>) -> Unit = {},
    val pair: () -> Unit = {},
)

/** The connected computer, or else the last one. */
fun currentMac(): Exchange.MacInfo? = UiState.links.firstOrNull { it.connected } ?: UiState.links.firstOrNull()

@Composable
fun FilesScreen(phone: Browser, mac: Browser, allFiles: Boolean, actions: FilesActions) {
    var onMac by remember { mutableStateOf(false) }
    val link = currentMac()
    val b = if (onMac) mac else phone
    BackHandler(b.path.isNotEmpty()) { b.up() }
    Column(Modifier.fillMaxSize()) {
        TabRow(if (onMac) 1 else 0) {
            Tab(!onMac, { onMac = false }, Modifier.heightIn(min = 48.dp)) { Text("This phone") }
            Tab(onMac, { onMac = true }, Modifier.heightIn(min = 48.dp)) { Text(link?.name ?: "Your computer", maxLines = 1, overflow = TextOverflow.Ellipsis) }
        }
        when {
            !onMac && !allFiles -> Message("Allow access to all files to see them here.", "Open settings", actions.openAccess)
            UiState.macs.isEmpty() -> Message("Pair a computer first, to send files both ways.", "Pair a computer", actions.pair)
            onMac && link?.connected != true -> Message("Your computer is not connected. Open DroidDrop on it; it can keep running with its window closed.", null) {}
            else -> {
                // Loads when first shown, and again once the computer is back.
                LaunchedEffect(onMac, link?.connected, link?.browsing) { if (!onMac || link?.connected == true) b.open(b.path) }
                Listing(b, onMac, Modifier.weight(1f))
                Transfer(link)
                Bottom(b, onMac, link, actions)
            }
        }
    }
}

@Composable
private fun Message(text: String, button: String?, act: () -> Unit) {
    Column(Modifier.fillMaxSize().padding(32.dp), Arrangement.spacedBy(16.dp, Alignment.CenterVertically), Alignment.CenterHorizontally) {
        Text(text, textAlign = TextAlign.Center)
        if (button != null) Button(act) { Text(button) }
    }
}

@Composable
private fun Listing(b: Browser, onMac: Boolean, modifier: Modifier) {
    var menu by remember { mutableStateOf(false) }
    Column(modifier) {
        Row(Modifier.fillMaxWidth().padding(horizontal = 4.dp), verticalAlignment = Alignment.CenterVertically) {
            IconButton({ b.up() }, enabled = b.path.isNotEmpty()) { Icon(painterResource(R.drawable.ic_back), "Up one folder") }
            Text(
                b.path.substringAfterLast('/').ifEmpty { if (onMac) "Shared folders" else "Phone storage" },
                Modifier.weight(1f), style = MaterialTheme.typography.titleMedium, maxLines = 1, overflow = TextOverflow.Ellipsis,
            )
            if (b.selected.isNotEmpty()) TextButton({ b.selected = emptySet() }) { Text("Clear") }
            else if (b.shown.isNotEmpty()) TextButton({ b.selected = b.shown.map { it.name }.toSet() }) { Text("Select all") }
            Box {
                IconButton({ menu = true }) { Icon(painterResource(R.drawable.ic_sort), "Sort") }
                DropdownMenu(menu, { menu = false }) {
                    Sort.entries.forEach { s ->
                        DropdownMenuItem({ Text(if (s == b.sort) "✓ ${s.label}" else s.label) }, { b.sort = s; menu = false })
                    }
                }
            }
        }
        if (b.entries.size > 12) OutlinedTextField(
            b.filter, { b.filter = it }, Modifier.fillMaxWidth().padding(horizontal = 16.dp),
            placeholder = { Text("Find in this folder") }, singleLine = true, shape = RoundedCornerShape(12.dp),
        )
        if (b.loading && b.entries.isEmpty()) Box(Modifier.fillMaxSize(), Alignment.Center) { CircularProgressIndicator() }
        else if (b.problem != null) Column(Modifier.fillMaxSize().padding(32.dp), Arrangement.spacedBy(16.dp, Alignment.CenterVertically), Alignment.CenterHorizontally) {
            Text(b.problem!!, textAlign = TextAlign.Center)
            OutlinedButton({ b.open(b.path) }) { Text("Try again") }
        }
        else if (b.shown.isEmpty()) Box(Modifier.fillMaxSize(), Alignment.Center) { Text(if (b.filter.isBlank()) "This folder is empty" else "Nothing found") }
        else LazyColumn(Modifier.fillMaxSize().padding(top = 8.dp)) {
            items(b.shown, key = { it.name }) { e -> Line(b, e, onMac) }
        }
    }
}

@Composable
private fun Line(b: Browser, e: Entry, onMac: Boolean) {
    val picked = e.name in b.selected
    val colors = MaterialTheme.colorScheme
    Surface(color = if (picked) colors.secondaryContainer else colors.surface) {
        Row(
            Modifier.fillMaxWidth().clickable { if (e.dir) b.open(b.join(e.name)) else b.toggle(e.name) }.padding(start = 16.dp, end = 4.dp).heightIn(min = 60.dp),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            val picture = if (onMac || e.dir) null else thumbnail(b.join(e.name), e)
            if (picture != null) Image(picture.asImageBitmap(), null, Modifier.size(40.dp).clip(RoundedCornerShape(6.dp)), contentScale = ContentScale.Crop)
            else Icon(painterResource(if (e.dir) R.drawable.ic_folder else R.drawable.ic_file), null, Modifier.size(40.dp).padding(4.dp), if (e.dir) colors.primary else colors.outline)
            Column(Modifier.weight(1f)) {
                Text(e.name, maxLines = 1, overflow = TextOverflow.Ellipsis)
                val now = System.currentTimeMillis()
                val date = if (now - e.mtime * 1000 in 0..59_999) "just now"
                    else DateUtils.getRelativeTimeSpanString(e.mtime * 1000, now, DateUtils.MINUTE_IN_MILLIS).toString()
                Hint(if (e.dir) date else "${formatBytes(e.size)}, $date")
            }
            Checkbox(picked, { b.toggle(e.name) }, Modifier.semantics { contentDescription = "Select ${e.name}" })
        }
    }
}


private val thumbnails = LruCache<String, Bitmap>(200)

@Composable
private fun thumbnail(path: String, e: Entry): Bitmap? {
    val kind = when (e.name.substringAfterLast('.', "").lowercase()) {
        "jpg", "jpeg", "png", "webp", "gif", "heic", "heif" -> 1
        "mp4", "mkv", "webm", "3gp", "mov" -> 2
        else -> return null
    }
    val key = "$path|${e.mtime}"
    var picture by remember(key) { mutableStateOf(thumbnails[key]) }
    LaunchedEffect(key) {
        if (picture == null) picture = withContext(Dispatchers.IO) {
            val f = File(Environment.getExternalStorageDirectory(), path)
            runCatching {
                if (kind == 1) ThumbnailUtils.createImageThumbnail(f, Size(120, 120), null) else ThumbnailUtils.createVideoThumbnail(f, Size(120, 120), null)
            }.getOrNull()?.also { thumbnails.put(key, it) }
        }
    }
    return picture
}

/** How sending to the computer is going. */
@Composable
fun Transfer(link: Exchange.MacInfo?) {
    if (link == null || link.files == 0) return
    HorizontalDivider()
    Column(Modifier.fillMaxWidth().padding(16.dp), Arrangement.spacedBy(8.dp)) {
        val done = link.filesDone + link.filesFailed
        Text(
            when {
                link.busy && !link.connected -> "${fileCount(link.files - done)} waiting. Open DroidDrop on ${link.name}."
                link.busy -> "Sending to ${link.name}, $done of ${link.files}"
                link.filesFailed > 0 -> "${fileCount(link.filesFailed)} could not be sent to ${link.name}"
                else -> "${fileCount(link.files)} sent to ${link.name}, in Downloads/DroidDrop"
            })
        if (link.busy && link.connected) LinearProgressIndicator({ if (link.bytes > 0) (link.bytesDone.toDouble() / link.bytes).toFloat() else 0f }, Modifier.fillMaxWidth())
    }
}

@Composable
private fun Bottom(b: Browser, onMac: Boolean, link: Exchange.MacInfo?, actions: FilesActions) {
    if (b.selected.isEmpty()) return
    Surface(color = MaterialTheme.colorScheme.surfaceContainer) {
        Row(Modifier.fillMaxWidth().padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
            Text("${b.selected.size} selected", Modifier.weight(1f))
            Button({
                val paths = b.selected.map(b::join)
                b.selected = emptySet()
                if (onMac) actions.getFromMac(paths) else actions.sendToMac(paths)
            }) { Text(if (onMac) "Get on this phone" else "Send to ${link?.name?.take(20) ?: "computer"}", maxLines = 1) }
        }
    }
}

/** Everything the phone sends to, or asks of, a computer. */
object MacFiles {
    private val post: (() -> Unit) -> Unit = { android.os.Handler(android.os.Looper.getMainLooper()).post(it) }
    val phone = Browser(post) { Browse.list(Environment.getExternalStorageDirectory(), it) }
    val mac = Browser(post) {
        val x = ReceiverService.exchange ?: throw Refused("Turn on receiving first")
        x.list(currentMac()?.key ?: throw Refused("Open DroidDrop on your computer to connect"), it)
    }

    /** The computer to send to: the connected one, or the only one paired. */
    private fun target(): Pair<String, String>? =
        currentMac()?.let { it.key to it.name } ?: UiState.macs.firstOrNull()?.let { it.tokenHash to it.name }

    fun sendPaths(context: Context, paths: List<String>, problem: (String) -> Unit) = thread {
        val offers = ArrayList<Exchange.Offer>()
        try {
            for (p in paths) Browse.walk(Browse.at(Environment.getExternalStorageDirectory(), p)) { rel, f ->
                offers += Exchange.Offer(rel, f.length(), f.lastModified() / 1000) { f.inputStream() }
            }
            send(context, offers)
        } catch (e: Refused) {
            post { problem(e.message ?: "Could not send") }
        }
    }

    fun send(context: Context, offers: List<Exchange.Offer>) {
        if (offers.isEmpty()) throw Refused("There are no files in there")
        val (key, name) = target() ?: throw Refused("Pair a computer first")
        val x = ReceiverService.exchange ?: throw Refused("Turn on receiving first")
        x.send(key, name, offers)
    }

    fun get(paths: List<String>, problem: (String) -> Unit) = thread {
        try {
            val x = ReceiverService.exchange ?: throw Refused("Turn on receiving first")
            x.fetch(currentMac()?.key ?: throw Refused("Open DroidDrop on your computer to connect"), paths)
            post { problem("On its way to ${UiState.folder}") }
        } catch (e: Refused) {
            post { problem(e.message ?: "Could not get the files") }
        }
    }
}
