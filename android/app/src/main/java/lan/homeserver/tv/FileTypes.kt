package lan.homeserver.tv

// The MIME types the system file picker filters on, from a file input's
// accept attribute (MIME types and ".ext" extensions, possibly comma
// separated in one entry). An empty list means no filter: when an extension
// has no MIME type the device knows (".srt"), filtering on the rest would hide
// the very files the input asks for.
object FileTypes {
    fun mimeTypes(accept: List<String>, mimeForExtension: (String) -> String?): List<String> {
        val types = linkedSetOf<String>()
        for (entry in accept.flatMap { it.split(',') }) {
            val t = entry.trim().lowercase()
            when {
                t.isEmpty() -> continue
                t.startsWith(".") -> types += mimeForExtension(t.removePrefix(".")) ?: return emptyList()
                t.contains('/') -> types += t
                else -> return emptyList()
            }
        }
        return types.toList()
    }
}
