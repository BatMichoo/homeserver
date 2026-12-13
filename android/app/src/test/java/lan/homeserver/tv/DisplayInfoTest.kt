package lan.homeserver.tv

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Test

class DisplayInfoTest {
    @Test
    fun aFourKHdrTvShowingItsUiAt1080p() {
        val j = JSONObject(DisplayInfo.json(1920 to 1080, listOf(1920 to 1080, 3840 to 2160, 1280 to 720), intArrayOf(2, 3, 1, 2)))
        assertEquals(1920, j.getInt("width"))
        assertEquals(1080, j.getInt("height"))
        assertEquals(3840, j.getInt("maxWidth"))
        assertEquals(2160, j.getInt("maxHeight"))
        assertEquals(listOf("dolbyvision", "hdr10", "hlg"), j.getJSONArray("hdr").toList())
    }

    @Test
    fun anSdrScreenWithoutModes() {
        val j = JSONObject(DisplayInfo.json(1920 to 1080, emptyList(), intArrayOf(9)))
        assertEquals(1920, j.getInt("maxWidth"))
        assertEquals(0, j.getJSONArray("hdr").length())
    }
}
