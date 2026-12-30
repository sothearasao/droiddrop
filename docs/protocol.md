# Wi-Fi protocol, version 5

The phone listens on TCP 47474 (TLS 1.3, self-signed certificate) and UDP 47475
(discovery). A device's **id** is the lowercase hex SHA-256 of its certificate.

## Discovery
The Mac broadcasts `DROIDDROP1?`, and also sends it to its gateway (the phone, when on
its hotspot) and to the last known address of each paired phone. The phone answers with JSON:
`{"id", "name", "port"}`. Nothing in the answer is trusted; the certificate is
checked on connection.

## Frames
A control frame is a 4-byte big-endian length (at most 4 MiB) and that many
bytes of UTF-8 JSON.

## Pairing
The phone shows an 8-character code (40 random bits). It works once, for five
minutes, and is dropped after five wrong tries.

    salt = SHA256(certificate) || nonce              nonce: 16 random bytes
    key  = PBKDF2-HMAC-SHA256(code, salt, 100000, 32)
    Mac   -> {"type":"pair","name","nonce":hex,"proof":hex HMAC(key,"client")}
    phone -> {"ok":true,"proof":hex HMAC(key,"server"),"token":hex}

The proofs cover the certificate each side sees, so somebody in the middle, who
has to use another certificate, fails. The Mac then pins the certificate and
stores the token.

## Session
    Mac   -> {"type":"session","token":hex,"dest":"Movies/Trip"}
    phone -> {"ok":true,"free":bytes,"version":5}

`dest` is a folder in the phone's shared storage, created if needed; "" means the
app's own choice. It is refused unless the app has "All files access". Version 1
(app 0.1.0) ignores `dest`, sends no `version`, and has no `hash` or `list`.

Requests may be pipelined. Replies come back in order.

* `{"type":"check","files":[{"path","size","mtime"}]}` ->
  `{"ok":true,"files":[{"state":"done"|"need","chunks":[...]}]}`.
  `chunks` lists the chunks of a half-sent file that the phone already has.
* `{"type":"file","path","size","mtime","index","offset","length"}`, then
  `length` raw bytes, then their 32-byte SHA-256 -> `{"ok":true}`.
  A file is sent whole (`index` 0) or in 16 MiB chunks. The phone writes to a
  hidden partial file and renames it once every chunk is in.
  With `"blocks":true` (version 3), the bytes come in blocks of at most 256 KiB:
  the real length and the length as sent (4 bytes each, big-endian), then the data.
  If the lengths differ, the block is raw deflate. `length` and the checksum always
  refer to the real data.
* `{"type":"hash","files":[{"path","size","offset","length"}]}` ->
  `{"ok":true,"hashes":[hex SHA-256]}`, with "" for a file that is missing or not
  `size` long. The Mac asks for at most 64 MiB at a time.
* `{"type":"list","path"}` -> `{"ok":true,"folders":[names]}`. `path` is within
  shared storage, whatever `dest` is; "" is the top. Hidden folders are left out.
* `{"type":"mkdir","path"}` -> `{"ok":true}`

Since version 4:

* `{"type":"ls","path"}` -> `{"ok":true,"entries":[{"name","dir","size","mtime"}],"free","total"}`. The last two are bytes on the storage, and missing from older apps.
* `{"type":"tree","path"}` -> one or more `{"ok":true,"offers":[{"path","size","mtime"}],"more":bool}`
  with every file below the path.
* `{"type":"get","path","size","offset","length"}` -> `{"ok":true}`, then `length` bytes and
  their SHA-256. If the phone fails to read on, it fills up with zeros and spoils the sum.
* `{"type":"wait","after":n,"browse":bool}` answers when the phone wants something, or after
  40 seconds: `{"ok":true,"batch":n,"offers":[{"id","path","size","mtime"}],"asks":[...]}`. The Mac
  keeps one of these open, as only the Mac can connect to the phone.
* `{"type":"take","id","offset","length"}` is `get` for an offered file, and
  `{"type":"got","batch":n,"failed":n}` ends a batch. Until then it is offered again.
* An ask is `{"ask":n,"type":"list","path"}` or `{"ask":n,"type":"send","paths"}`. The Mac replies with
  `{"type":"answer","ask":n,"entries":[...]}` or `"error"`.

A refused request answers `{"ok":false,"error":"..."}`.

Since version 5 the phone answers every piece of 1 MB or more at once, and holds back other answers for a
second at most. Older apps answer only when nothing more is coming in, so with those the computer stops
sending every few seconds until everything sent has an answer.

## Through a cable
When the phone is plugged in, the computer may also open sessions through adb, which connects to the same TCP
port on the phone (`tcp:47474`). Nothing else differs: TLS, the pinned certificate and the token are the same. adb
buffers without limit, so on these the computer sends at most 32 MB ahead of the phone's answers.
