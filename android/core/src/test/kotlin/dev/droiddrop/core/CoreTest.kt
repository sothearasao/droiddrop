package dev.droiddrop.core

import java.io.ByteArrayInputStream
import java.io.File
import java.nio.file.Files
import java.security.MessageDigest
import kotlin.random.Random
import kotlin.test.Test
import kotlin.test.assertContentEquals
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull

class CoreTest {
    private val root: File = Files.createTempDirectory("store").toFile()
    private val buf = ByteArray(8192)

    private fun wire(data: ByteArray, good: Boolean = true) = ByteArrayInputStream(
        data + MessageDigest.getInstance("SHA-256").digest(data).also { if (!good) it[0] = (it[0] + 1).toByte() })

    private fun Store.put(path: String, data: ByteArray, good: Boolean = true) =
        receive(Store.Chunk(path, data.size.toLong(), 1_700_000_000, 0, 0, data.size.toLong()), wire(data, good), buf) {}

    @Test fun `small file is stored and then counted as done`() {
        val s = Store(root)
        s.put("a/b.txt", "hello".toByteArray())
        assertEquals("hello", File(root, "a/b.txt").readText())
        assertNull(s.missing("a/b.txt", 5, 1_700_000_000))
        assertNotNull(s.missing("a/b.txt", 6, 1_700_000_000))
        assertNotNull(s.missing("a/b.txt", 5, 1_700_009_999))
    }

    @Test fun `damaged data never replaces a good file`() {
        val s = Store(root)
        s.put("x", "good".toByteArray())
        assertFailsWith<Refused> { s.put("x", "evil".toByteArray(), good = false) }
        assertEquals("good", File(root, "x").readText())
    }

    @Test fun `unsafe names are refused and the stream stays in step`() {
        val s = Store(root)
        for (p in listOf("../x", "/etc/x", "a/../../x", "", "a//b", "./a", ".droiddrop-partial/x")) {
            val data = "data".toByteArray()
            val input = wire(data)
            assertFailsWith<Refused>(p) { s.receive(Store.Chunk(p, 4, 0, 0, 0, 4), input, buf) {} }
            assertEquals(0, input.available(), p)
        }
    }

    @Test fun `blocks are unpacked and bad ones refused`() {
        val text = "the same words again and again ".repeat(1000).toByteArray()
        val z = java.util.zip.Deflater(1, true).apply { setInput(text); finish() }
        val packed = ByteArray(text.size).let { it.copyOf(z.deflate(it)) }
        fun block(real: Int, data: ByteArray) =
            java.nio.ByteBuffer.allocate(8 + data.size).putInt(real).putInt(data.size).put(data).array()
        val plain = "plain".toByteArray()
        val input = java.io.DataInputStream(BlockInput(ByteArrayInputStream(block(text.size, packed) + block(5, plain))))
        assertContentEquals(text + plain, ByteArray(text.size + 5).also { input.readFully(it) })
        for (bad in listOf(block(5, ByteArray(6)), block(1 shl 30, plain), block(50, plain), block(0, ByteArray(0)))) {
            assertFailsWith<java.io.IOException> { BlockInput(ByteArrayInputStream(bad)).read(buf) }
        }
    }

    @Test fun `hash covers a range and needs the right size`() {
        val s = Store(root)
        s.put("x", "abcdef".toByteArray())
        val cd = MessageDigest.getInstance("SHA-256").digest("cd".toByteArray()).hex()
        assertEquals(cd, s.hash("x", 6, 2, 2, buf))
        assertEquals("", s.hash("x", 7, 2, 2, buf))
        assertEquals("", s.hash("x", 6, 5, 2, buf))
        assertEquals("", s.hash("missing", 6, 0, 6, buf))
        assertFailsWith<Refused> { s.hash("../x", 6, 0, 6, buf) }
    }

    @Test fun `large file resumes after a restart and accepts chunks in any order`() {
        val data = Random(1).nextBytes((Store.SPLIT_ABOVE + 5).toInt())
        fun send(s: Store, i: Int) {
            val off = i * Store.CHUNK_SIZE
            val part = data.copyOfRange(off.toInt(), minOf(off + Store.CHUNK_SIZE, data.size.toLong()).toInt())
            s.receive(Store.Chunk("big", data.size.toLong(), 1_700_000_000, i, off, part.size.toLong()), wire(part), buf) {}
        }
        val first = Store(root)
        send(first, 4); send(first, 1)
        assertFalse(File(root, "big").exists())
        val second = Store(root)
        assertEquals(listOf(1, 4), second.missing("big", data.size.toLong(), 1_700_000_000))
        send(second, 0); send(second, 3); send(second, 2)
        assertContentEquals(data, File(root, "big").readBytes())
        assertNull(second.missing("big", data.size.toLong(), 1_700_000_000))
    }

    @Test fun `a repeated chunk that ends after the file is complete keeps its date`() {
        val data = Random(2).nextBytes((Store.SPLIT_ABOVE + 5).toInt())
        val s = Store(root)
        fun chunk(i: Int): Pair<Store.Chunk, ByteArray> {
            val off = i * Store.CHUNK_SIZE
            val part = data.copyOfRange(off.toInt(), minOf(off + Store.CHUNK_SIZE, data.size.toLong()).toInt())
            return Store.Chunk("big", data.size.toLong(), 1_700_000_000, i, off, part.size.toLong()) to part
        }
        fun send(i: Int) = chunk(i).let { (c, part) -> s.receive(c, wire(part), buf) {} }
        for (i in 0..3) send(i)
        val (c, part) = chunk(0)
        var seen = 0L
        s.receive(c, wire(part), buf) { n ->
            val before = seen
            seen += n
            if (before < 1_000_000 && seen >= 1_000_000) send(4) // completes the file halfway through the repeat
        }
        assertContentEquals(data, File(root, "big").readBytes())
        assertNull(s.missing("big", data.size.toLong(), 1_700_000_000))
    }

    @Test fun `files are offered once and again only until fetched`() {
        val x = Exchange()
        val m = org.json.JSONObject()
        assertEquals(0, x.await("k", "computer", m, 0).getJSONArray("asks").length())
        x.send("k", "computer", List(501) { Exchange.Offer("f$it", 1, 0) { ByteArrayInputStream(ByteArray(1)) } })
        val first = x.await("k", "computer", m, 0)
        assertEquals(500, first.getJSONArray("offers").length())
        assertEquals(first.getInt("batch"), x.await("k", "computer", m, 0).getInt("batch")) // not confirmed yet
        val second = x.await("k", "computer", org.json.JSONObject().put("after", first.getInt("batch")), 0)
        assertEquals(1, second.getJSONArray("offers").length())
        val id = first.getJSONArray("offers").getJSONObject(0).getString("id")
        assertEquals("f0", x.offer("k", id).name)
        assertFailsWith<Refused> { x.offer("other", id) }
        x.got("k", org.json.JSONObject().put("batch", first.getInt("batch")).put("failed", 2))
        x.got("k", org.json.JSONObject().put("batch", second.getInt("batch")))
        assertFailsWith<Refused> { x.offer("k", id) }
        val i = x.macs().single()
        assertEquals(listOf(501, 499, 2), listOf(i.files, i.filesDone, i.filesFailed))
        assertFalse(i.busy)
    }

    @Test fun `folders come first and numbers sort as numbers`() {
        for (n in listOf("a10.txt", "a2.txt", "B.txt", ".hidden")) File(root, n).writeText("x")
        File(root, "zoo").mkdir()
        assertEquals(listOf("zoo", "a2.txt", "a10.txt", "B.txt"), Browse.list(root, "").map { it.name })
        assertFailsWith<Refused> { Browse.list(root, "../") }
        assertFailsWith<Refused> { Browse.list(root, "missing") }
    }

    @Test fun `pairing code works once, expires, and allows five tries`() {
        var time = 0L
        val fp = ByteArray(32)
        val nonce = ByteArray(16)
        val p = Pairing(fp) { time }
        fun proof(code: String) = Pairing.mac(Pairing.key(code, fp, nonce), "client")

        val code = p.open().text
        assertNotNull(p.accept(nonce, proof(code)))
        assertFailsWith<Refused> { p.accept(nonce, proof(code)) }

        val old = p.open().text
        time += Pairing.LIFETIME_MS
        assertFailsWith<Refused> { p.accept(nonce, proof(old)) }

        val guessed = p.open().text
        repeat(5) { assertNull(p.accept(nonce, ByteArray(32))) }
        assertFailsWith<Refused> { p.accept(nonce, proof(guessed)) }
    }

    @Test fun `paired Macs survive a restart and can be removed`() {
        val f = File(root, "macs.json")
        val token = PairedMacs(f).add("My computer")
        val again = PairedMacs(f)
        assertEquals("My computer", again.find(token)?.name)
        assertNull(again.find("nope"))
        again.remove(again.all().single())
        assertNull(PairedMacs(f).find(token))
    }
}
