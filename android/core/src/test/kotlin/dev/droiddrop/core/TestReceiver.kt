package dev.droiddrop.core

import java.io.File

/** Runs the receiver on a computer, for scripts/interop-test.sh. Args: default folder, state, port, discovery port, shared storage. */
fun main(args: Array<String>) {
    val state = File(args[1])
    val identity = Identity.loadOrCreate(state)
    val pairing = Pairing(identity.fingerprint)
    val exchange = Exchange()
    val receiver = Receiver("Test phone", identity, PairedMacs(File(state, "macs.json")), pairing, { Places(File(args[0]), args.getOrNull(4)?.let(::File)) },
        object : Receiver.Events {
            override fun onRefused(path: String, reason: String) = println("REFUSED $path: $reason")
        }, exchange)
    println("PORT=" + receiver.start(args[2].toInt(), args[3].toInt()))
    println("CODE=" + pairing.open().text)
    // Plays the phone's owner: "send PATH", "list PATH" or "fetch PATH", one a line.
    for (line in generateSequence(::readLine)) {
        val what = line.substringBefore(' ')
        val path = line.substringAfter(' ', "")
        val mac = exchange.macs().firstOrNull { it.connected }
        try {
            if (mac == null) throw Refused("no computer")
            when (what) {
                "send" -> {
                    val o = ArrayList<Exchange.Offer>()
                    Browse.walk(File(path)) { rel, f -> o += Exchange.Offer(rel, f.length(), f.lastModified() / 1000) { f.inputStream() } }
                    exchange.send(mac.key, mac.name, o)
                    while (exchange.macs().first { it.key == mac.key }.busy) Thread.sleep(50)
                    println("SENT " + exchange.macs().first { it.key == mac.key })
                }
                "list" -> println("LIST " + exchange.list(mac.key, path).joinToString(",") { it.name + if (it.dir) "/" else "" })
                "fetch" -> { exchange.fetch(mac.key, listOf(path)); println("FETCHING") }
            }
        } catch (e: Refused) {
            println("ERROR " + e.message)
        }
    }
    Thread.currentThread().join()
}
