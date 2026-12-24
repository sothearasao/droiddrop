package dev.droiddrop.core

import java.io.File

/** Runs the web page on a computer. Args: folder to save to, port, files to offer. Allows every guest. */
fun main(args: Array<String>) {
    lateinit var web: WebShare
    val offered = HashSet<String>()
    web = WebShare("My phone", { File(args[0]) }, object : WebShare.Events {
        override fun onChange() {
            for (g in web.guests()) {
                if (offered.add(g.id)) web.send(g.id, args.drop(2).map { p ->
                    val f = File(p)
                    WebShare.Item(f.name, f.length(), java.net.URLConnection.guessContentTypeFromName(f.name) ?: "application/octet-stream") { f.inputStream() }
                })
                if (g.permission == WebShare.Permission.ASKING) web.answer(g.id, true)
            }
        }
        override fun onFile(guest: String, file: File) = println("GOT $guest ${file.name} ${file.length()}")
    })
    web.start(args[1].toInt())
    println("LINK=" + web.link("127.0.0.1"))
    Thread.currentThread().join()
}
