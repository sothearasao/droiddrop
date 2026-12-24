package dev.droiddrop.core

import org.json.JSONObject
import java.io.ByteArrayInputStream
import java.io.File
import java.net.HttpURLConnection
import java.net.Socket
import java.net.URI
import java.nio.file.Files
import java.util.zip.ZipInputStream
import kotlin.concurrent.thread
import kotlin.random.Random
import kotlin.test.AfterTest
import kotlin.test.Test
import kotlin.test.assertContentEquals
import kotlin.test.assertEquals
import kotlin.test.assertFalse
import kotlin.test.assertTrue

class WebShareTest {
    private val dir: File = Files.createTempDirectory("web").toFile()
    private val got = java.util.Collections.synchronizedList(ArrayList<File>())
    private val web = WebShare("My phone", { dir }, object : WebShare.Events {
        override fun onFile(guest: String, file: File) { got += file }
    }).apply { start(0) }
    private val link = web.link("127.0.0.1")
    private val base = link.substringBeforeLast('/')

    @AfterTest fun stop() = web.stop()

    private class Answer(val status: Int, val body: ByteArray, val headers: Map<String?, List<String>>) {
        val json get() = JSONObject(String(body))
    }

    private fun call(url: String, body: ByteArray? = null, vararg headers: Pair<String, String>): Answer {
        val c = URI(url).toURL().openConnection() as HttpURLConnection
        headers.forEach { c.setRequestProperty(it.first, it.second) }
        if (body != null) { c.requestMethod = "POST"; c.doOutput = true; c.setFixedLengthStreamingMode(body.size); c.outputStream.use { it.write(body) } }
        val status = c.responseCode
        return Answer(status, (if (status < 400) c.inputStream else c.errorStream)?.readBytes() ?: ByteArray(0), c.headerFields)
    }

    private fun join(name: String) = call("$base/api/${link.substringAfterLast('/')}/join", """{"name":"$name"}""".toByteArray()).json.getString("guest")

    private fun item(name: String, data: ByteArray, type: String = "application/pdf") = WebShare.Item(name, data.size.toLong(), type) { ByteArrayInputStream(data) }

    @Test fun `only the right link opens the page`() {
        assertTrue("DroidDrop" in String(call(link).body))
        assertEquals(404, call("$base/").status)
        assertEquals(404, call("$base/" + "0".repeat(32)).status)
        assertEquals(404, call("$base/api/nobody/poll").status)
        assertEquals(404, call("$base/api/wrong/join", "{}".toByteArray()).status)
    }

    @Test fun `files reach only the chosen guest, whole, in part and as a zip`() {
        val anna = join("Anna"); val ben = join("Ben")
        assertEquals(listOf("Anna", "Ben"), web.guests().map { it.name })
        val data = Random(1).nextBytes(700_000)
        val a = item("ünï \"x\".pdf", data); val b = item("b.txt", "bee".toByteArray()); val b2 = item("b.txt", "two".toByteArray())
        web.send(anna, listOf(a, b, b2))
        val m = call("$base/api/$anna/poll?v=1").json
        assertEquals(3, m.getJSONArray("items").length())
        val whole = call("$base/get/$anna/${a.id}/x")
        assertContentEquals(data, whole.body)
        assertTrue(whole.headers["Content-Disposition"]!![0].startsWith("attachment"))
        val part = call("$base/get/$anna/${a.id}/x", null, "Range" to "bytes=1000-")
        assertEquals(206, part.status)
        assertContentEquals(data.copyOfRange(1000, data.size), part.body)
        assertEquals(416, call("$base/get/$anna/${a.id}/x", null, "Range" to "bytes=9999999-").status)
        assertEquals(404, call("$base/get/$ben/${a.id}/x").status)
        val zip = ZipInputStream(ByteArrayInputStream(call("$base/zip/$anna/a.zip").body))
        val names = HashMap<String, String>()
        while (true) { val e = zip.nextEntry ?: break; names[e.name] = String(zip.readBytes()).take(3) }
        assertEquals("bee", names["b.txt"]); assertEquals("two", names["b (2).txt"]); assertEquals(3, names.size)
        assertEquals(3, web.guests()[0].taken)
    }

    @Test fun `a page or drawing is never shown as part of the site`() {
        val g = join("G")
        val evil = item("x.html", "<script>".toByteArray(), "text/html"); val svg = item("x.svg", "<svg/>".toByteArray(), "image/svg+xml")
        web.send(g, listOf(evil, svg))
        for (i in listOf(evil, svg)) {
            val r = call("$base/get/$g/${i.id}/x?view=1")
            assertEquals("application/octet-stream", r.headers["Content-Type"]!![0])
            assertTrue(r.headers["Content-Disposition"]!![0].startsWith("attachment"))
        }
    }

    @Test fun `a new file wakes a waiting guest`() {
        val g = join("G")
        thread { Thread.sleep(300); web.send(g, listOf(item("n", ByteArray(1)))) }
        val start = System.currentTimeMillis()
        assertEquals(1, call("$base/api/$g/poll?v=1").json.getJSONArray("items").length())
        assertTrue(System.currentTimeMillis() - start in 200..5000)
    }

    @Test fun `guests send only after the owner allows it, and never replace files`() {
        val g = join("Anna")
        val data = Random(2).nextBytes(300_000)
        fun put(name: String) = call("$base/api/$g/file?name=" + java.net.URLEncoder.encode(name, "UTF-8"), data)
        assertEquals(403, put("a.jpg").status)
        fun ask(answer: Boolean): Boolean {
            thread { while (web.guests()[0].permission != WebShare.Permission.ASKING) Thread.sleep(10); web.answer(g, answer) }
            return call("$base/api/$g/ask", """{"files":2,"bytes":600000}""".toByteArray()).json.getBoolean("ok")
        }
        assertFalse(ask(false)); assertEquals(403, put("a.jpg").status)
        assertTrue(ask(true))
        assertEquals(200, put("a.jpg").status); assertEquals(200, put("a.jpg").status)
        assertEquals(200, put("../../.evil/x:y").status); assertEquals(200, put("").status)
        assertEquals(setOf("a.jpg", "a (2).jpg", "／..／.evil／x：y", "File"), got.map { it.name }.toSet())
        assertTrue(got.all { it.parentFile == dir && it.readBytes().contentEquals(data) })
        assertEquals(0, File(dir, Store.TEMP_DIR).list()!!.size)
    }

    @Test fun `a broken upload leaves nothing behind`() {
        val g = join("G")
        web.answer(g, true)
        Socket("127.0.0.1", web.port).use {
            it.getOutputStream().write("POST /api/$g/file?name=half HTTP/1.1\r\nContent-Length: 1000\r\n\r\nabc".toByteArray())
            Thread.sleep(200)
        }
        Thread.sleep(300)
        assertFalse(File(dir, "half").exists())
        assertEquals(0, File(dir, Store.TEMP_DIR).list()!!.size)
    }

    @Test fun `long names keep their ending`() {
        val n = WebShare.fileName("深".repeat(200) + ".jpeg")
        assertTrue(n.endsWith(".jpeg") && n.toByteArray().size <= 200)
    }

    @Test fun `an iPhone can read the link over NFC`() {
        val url = "http://192.168.1.20:47480/" + "ab".repeat(16)
        val tag = NdefTag(url)
        fun send(hex: String) = tag.answer(hex.unhex()).hex()
        assertEquals("9000", send("00a4040007d276000085010100"))
        assertEquals("9000", send("00a4000c02e103"))
        assertEquals("000f2000f0003404 06e1040400 00ff9000".replace(" ", ""), send("00b000000f"))
        assertEquals("9000", send("00a4000c02e104"))
        val size = send("00b0000002").substring(0, 4).toInt(16)
        assertFalse(tag.wasRead) // only its length so far
        val record = tag.answer(byteArrayOf(0, 0xB0.toByte(), 0, 2, size.toByte())).dropLast(2).toByteArray()
        assertEquals(size, record.size)
        assertTrue(tag.wasRead)
        assertEquals(3, record[4].toInt()) // stands for http://
        assertEquals(url.removePrefix("http://"), String(record, 5, record.size - 5))
        assertEquals("6a82", send("00a4040006d27600008501"))
    }
}
