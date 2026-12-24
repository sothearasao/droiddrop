package dev.droiddrop.app

import android.content.ContentResolver
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.provider.OpenableColumns
import androidx.core.content.IntentCompat
import dev.droiddrop.core.WebShare
import java.io.ByteArrayInputStream
import java.io.File
import java.io.FileNotFoundException

/** Turns what other apps share, or the file picker returns, into files to send. */
object SharedFiles {
    /** The files in a share from another app. */
    fun uris(intent: Intent): List<Uri> = when (intent.action) {
        Intent.ACTION_SEND -> listOfNotNull(IntentCompat.getParcelableExtra(intent, Intent.EXTRA_STREAM, Uri::class.java))
        Intent.ACTION_SEND_MULTIPLE -> IntentCompat.getParcelableArrayListExtra(intent, Intent.EXTRA_STREAM, Uri::class.java).orEmpty()
        else -> emptyList()
    }

    fun text(intent: Intent): WebShare.Item? {
        val text = intent.getStringExtra(Intent.EXTRA_TEXT)?.takeIf { intent.action == Intent.ACTION_SEND } ?: return null
        val bytes = text.toByteArray()
        return WebShare.Item("Shared text.txt", bytes.size.toLong(), "text/plain") { ByteArrayInputStream(bytes) }
    }

    /** Reads names and sizes, so not on the main thread. Leaves out what cannot be read. */
    fun items(context: Context, uris: List<Uri>): List<WebShare.Item> = uris.mapNotNull { uri ->
        // Any app can send us a link to a file. A file:// one could point at our own private files.
        if (uri.scheme != ContentResolver.SCHEME_CONTENT) return@mapNotNull null
        runCatching { item(context.applicationContext, uri) }.getOrNull()
    }

    private fun item(context: Context, uri: Uri): WebShare.Item {
        val r = context.contentResolver
        var name: String? = null
        var size = -1L
        r.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use {
            if (it.moveToFirst()) {
                name = it.getString(0)
                if (!it.isNull(1)) size = it.getLong(1)
            }
        }
        val type = r.getType(uri) ?: "application/octet-stream"
        val title = name ?: uri.lastPathSegment ?: "File"
        fun open() = r.openInputStream(uri) ?: throw FileNotFoundException(title)
        // What the file really holds; some apps report a wrong size or none.
        val real = runCatching { r.openAssetFileDescriptor(uri, "r")?.use { it.length } }.getOrNull() ?: -1
        if (real >= 0) return WebShare.Item(title, real, type, ::open)
        if (size >= 0 && uri.authority == "media") return WebShare.Item(title, size, type, ::open)
        val copy = File.createTempFile("share", null, folder(context))
        open().use { i -> copy.outputStream().use { i.copyTo(it) } }
        return WebShare.Item(title, copy.length(), type) { copy.inputStream() }
    }

    private fun folder(context: Context) = File(context.cacheDir, "shared").apply { mkdirs() }

    fun clearCopies(context: Context) { folder(context).listFiles()?.forEach { it.delete() } }
}
