package lan.homeserver.tv

// What the screen can show, for the media player: WebView reports the size
// the page is drawn at (1080p on most TVs, whatever the panel) and never
// says the screen shows HDR, so the player asks the app. Built from plain
// numbers so it runs as a JVM test.
object DisplayInfo {
    // Display.HdrCapabilities' HDR_TYPE_* values, by name.
    private val hdrNames = mapOf(1 to "dolbyvision", 2 to "hdr10", 3 to "hlg", 4 to "hdr10plus")

    // json is {"width","height" (the mode now), "maxWidth","maxHeight" (the
    // largest mode the screen has), "hdr" (the HDR types it shows)}.
    fun json(current: Pair<Int, Int>, modes: List<Pair<Int, Int>>, hdrTypes: IntArray): String {
        val largest = (modes + current).maxByOrNull { it.first.toLong() * it.second } ?: current
        val hdr = hdrTypes.toSortedSet().mapNotNull { hdrNames[it] }.joinToString(",") { "\"$it\"" }
        return """{"width":${current.first},"height":${current.second},""" +
            """"maxWidth":${largest.first},"maxHeight":${largest.second},"hdr":[$hdr]}"""
    }
}
