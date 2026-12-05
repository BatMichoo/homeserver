package lan.homeserver.tv

import org.junit.Assert.assertEquals
import org.junit.Test

// The picker's MIME filter, built from a file input's accept attribute. The
// extension lookup is passed in (MimeTypeMap in the app), so this runs as a
// plain JVM test.
class FileTypesTest {
    private val known = mapOf("pdf" to "application/pdf", "zip" to "application/zip", "torrent" to "application/x-bittorrent")
    private fun lookup(ext: String): String? = known[ext]

    @Test
    fun mimeTypesPassThrough() {
        assertEquals(listOf("image/*", "application/pdf"), FileTypes.mimeTypes(listOf("image/*", "application/pdf"), ::lookup))
    }

    @Test
    fun extensionsAreLookedUp() {
        // The receipt form: accept="image/*,.pdf"
        assertEquals(listOf("image/*", "application/pdf"), FileTypes.mimeTypes(listOf("image/*", ".pdf"), ::lookup))
    }

    @Test
    fun commaSeparatedEntriesAreSplit() {
        // WebView may hand over the attribute unsplit.
        assertEquals(listOf("image/*", "application/pdf"), FileTypes.mimeTypes(listOf("image/*, .PDF"), ::lookup))
    }

    @Test
    fun anUnknownExtensionMeansNoFilter() {
        // Subtitles: .srt has no MIME type Android knows, and filtering on
        // the rest would hide the very files the input asks for.
        assertEquals(emptyList<String>(), FileTypes.mimeTypes(listOf(".srt", ".zip"), ::lookup))
    }

    @Test
    fun noAcceptMeansNoFilter() {
        assertEquals(emptyList<String>(), FileTypes.mimeTypes(emptyList(), ::lookup))
        assertEquals(emptyList<String>(), FileTypes.mimeTypes(listOf(""), ::lookup))
    }

    @Test
    fun duplicatesAreDropped() {
        assertEquals(listOf("application/x-bittorrent"), FileTypes.mimeTypes(listOf(".torrent", "application/x-bittorrent"), ::lookup))
    }
}
