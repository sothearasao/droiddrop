package dev.droiddrop.app

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.LifecycleResumeEffect
import com.google.zxing.BarcodeFormat
import com.google.zxing.EncodeHintType
import com.google.zxing.qrcode.QRCodeWriter
import dev.droiddrop.core.WebShare

enum class Nfc { NONE, OFF, ON }

class NearbyActions(
    val back: () -> Unit = {},
    val choose: () -> Unit = {},
    val tapGuest: (WebShare.GuestInfo) -> Unit = {},
    val hotspot: (Boolean) -> Unit = {},
    val stop: () -> Unit = {},
)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun NearbyScreen(nfc: Nfc, actions: NearbyActions) {
    val s = NearbyState
    val view = LocalView.current
    DisposableEffect(s.on) {
        view.keepScreenOn = s.on
        onDispose { view.keepScreenOn = false }
    }
    LifecycleResumeEffect(Unit) {
        s.inView = true
        onPauseOrDispose { s.inView = false }
    }
    Scaffold(topBar = {
        TopAppBar(
            title = { Text("Share with iPhone") },
            navigationIcon = { TextButton(actions.back) { Text("Back") } },
            actions = { if (s.on) TextButton(actions.stop) { Text("Stop sharing") } },
        )
    }) { pad ->
        LazyColumn(
            Modifier.fillMaxSize().padding(pad),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            item { FilesCard(actions.choose) }
            s.problem?.let { p -> item { Text(p, color = MaterialTheme.colorScheme.error) } }
            if (s.guests.isNotEmpty()) item { GuestsCard(actions.tapGuest) }
            if (s.on) item { ConnectCard(nfc, actions.hotspot) }
            if (s.received.isNotEmpty()) {
                item { Text("Received", style = MaterialTheme.typography.titleMedium) }
                items(s.received) { Text(it, style = MaterialTheme.typography.bodyMedium) }
            }
        }
    }
    s.guests.firstOrNull { it.permission == WebShare.Permission.ASKING }?.let { g ->
        AlertDialog(
            onDismissRequest = {},
            title = { Text("${g.name} wants to send you files") },
            text = { Text("${fileCount(g.askedFiles)}, ${formatBytes(g.askedBytes)}. Until you stop sharing, ${g.name} can then send more without asking.") },
            confirmButton = { Button({ NearbyService.answer(g.id, true) }) { Text("Accept") } },
            dismissButton = { TextButton({ NearbyService.answer(g.id, false) }) { Text("Decline") } },
        )
    }
}

@Composable
private fun FilesCard(choose: () -> Unit) {
    val s = NearbyState
    Section {
        val n = s.chosen.size
        Text(if (n == 0) "What do you want to send?" else "${fileCount(n)} ready", style = MaterialTheme.typography.titleMedium)
        Text(
            when {
                s.preparing -> "Getting the files ready"
                n == 0 -> "Choose files here, or use Share in any app. To only receive, just let them connect."
                s.guests.isEmpty() -> "Now let the other person connect below."
                else -> "Tap a name to send."
            })
        if (n > 0) Hint(s.chosen.take(3).joinToString(", ") { it.name } + if (n > 3) " and ${n - 3} more" else "")
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            if (n == 0) Button(choose, enabled = !s.preparing) { Text("Choose files") }
            else {
                OutlinedButton(choose) { Text("Choose others") }
                TextButton({ s.chosen = emptyList() }) { Text("Clear") }
            }
        }
    }
}

@Composable
private fun GuestsCard(tap: (WebShare.GuestInfo) -> Unit) {
    val s = NearbyState
    Section {
        Text("Connected", style = MaterialTheme.typography.titleMedium)
        s.guests.forEach { g ->
            Row(
                Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp)).clickable { tap(g) }.padding(vertical = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                val colors = MaterialTheme.colorScheme
                Box(
                    Modifier.size(48.dp).background(if (g.online) colors.primary else colors.outlineVariant, CircleShape),
                    contentAlignment = Alignment.Center,
                ) {
                    if (g.sending || g.receiving) CircularProgressIndicator(Modifier.size(48.dp), color = colors.tertiary)
                    Text(String(Character.toChars(g.name.codePointAt(0))).uppercase(),
                        color = if (g.online) colors.onPrimary else colors.onSurfaceVariant, style = MaterialTheme.typography.titleMedium)
                }
                Column(Modifier.weight(1f)) {
                    Text(g.name, style = MaterialTheme.typography.titleMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    Hint(status(g))
                }
                if (s.chosen.isNotEmpty()) Button({ tap(g) }) { Text("Send") }
                else TextButton({ NearbyService.remove(g.id) }) { Text("Remove") }
            }
        }
    }
}

private fun status(g: WebShare.GuestInfo): String = when {
    g.receiving -> "Sending to you, ${formatBytes(g.bytes)}"
    g.sending -> "Saving, ${formatBytes(g.bytes)}"
    !g.online -> "Closed the page. They can open it again."
    g.offered > 0 && g.taken >= g.offered -> "Saved ${fileCount(g.offered)}"
    g.offered > 0 -> "${fileCount(g.offered - g.taken)} waiting on their screen"
    g.receivedFiles > 0 -> "Sent you ${fileCount(g.receivedFiles)}"
    else -> "Ready"
}

@Composable
private fun ConnectCard(nfc: Nfc, hotspot: (Boolean) -> Unit) {
    val s = NearbyState
    val net = s.hotspot
    val link = s.link
    Section {
        Text(if (s.guests.isEmpty()) "Let an iPhone connect" else "Add someone else", style = MaterialTheme.typography.titleMedium)
        // One code at a time, or the camera may pick the wrong one.
        var joined by remember(net) { mutableStateOf(false) }
        if (net != null && !joined) {
            Text("Step 1 of 2. Scan this with the iPhone camera to join this phone's Wi-Fi.")
            Code(net.code, "Code to join the Wi-Fi ${net.name}")
            Hint("Wi-Fi ${net.name}, password ${net.password}")
            Button({ joined = true }) { Text("Next") }
        } else if (link != null) {
            Text((if (net != null) "Step 2 of 2. " else "") +
                "Scan this with the iPhone camera.")
            Code(link, "Code to open the sharing page")
            if (s.touched) Hint("The other phone has read the link. Tap the message at the top of its screen.")
            else if (nfc == Nfc.ON) Hint("On some phones you can also touch the back of this phone with the top of the iPhone. If nothing happens or a card opens, use the code.")
            if (net != null) TextButton({ joined = false }) { Text("Show the Wi-Fi code again") }
        } else {
            Text("This phone is not on Wi-Fi. Use a temporary hotspot instead.")
        }
        if (nfc == Nfc.OFF) Hint("Turn on NFC in Settings to connect by touching the phones together.")
        if (net == null) {
            if (link != null) Hint("The iPhone must be on the same Wi-Fi. If it is not, or on public Wi-Fi, use the temporary hotspot, which is private.")
            OutlinedButton({ hotspot(true) }, enabled = !s.startingHotspot) {
                Text(if (s.startingHotspot) "Starting hotspot" else "Use a temporary hotspot")
            }
        } else {
            OutlinedButton({ hotspot(false) }) { Text("Turn off hotspot") }
        }
    }
}

/** Always dark on white, as cameras expect. */
@Composable
private fun Code(text: String, label: String) {
    val m = remember(text) { QRCodeWriter().encode(text, BarcodeFormat.QR_CODE, 0, 0, mapOf(EncodeHintType.MARGIN to 0)) }
    Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
        Canvas(
            Modifier.widthIn(max = 280.dp).fillMaxWidth().aspectRatio(1f).clip(RoundedCornerShape(16.dp))
                .background(Color.White).padding(20.dp).semantics { contentDescription = label }
        ) {
            val cell = size.width / m.width
            for (y in 0 until m.height) for (x in 0 until m.width) {
                // A hair larger than a cell, so no lines show between them.
                if (m[x, y]) drawRect(Color.Black, Offset(x * cell, y * cell), Size(cell + 0.6f, cell + 0.6f))
            }
        }
    }
}
