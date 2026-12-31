package io.qzz.ifly.agychat

import io.qzz.ifly.agychat.data.DraftImageUriCodec
import io.qzz.ifly.agychat.data.AgyJsonParser
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class PlanStepsAndDraftImagesTest {

    @Test
    fun normalizePlanStepStatusMapsAliasesConsistently() {
        assertEquals("done", AgyJsonParser.normalizePlanStepStatus("done"))
        assertEquals("done", AgyJsonParser.normalizePlanStepStatus("COMPLETED"))
        assertEquals("done", AgyJsonParser.normalizePlanStepStatus("finished"))
        assertEquals("in_progress", AgyJsonParser.normalizePlanStepStatus("in_progress"))
        assertEquals("in_progress", AgyJsonParser.normalizePlanStepStatus("in-progress"))
        assertEquals("in_progress", AgyJsonParser.normalizePlanStepStatus("running"))
        assertEquals("failed", AgyJsonParser.normalizePlanStepStatus("failed"))
        assertEquals("failed", AgyJsonParser.normalizePlanStepStatus("ERROR"))
        assertEquals("skipped", AgyJsonParser.normalizePlanStepStatus("skipped"))
        assertEquals("skipped", AgyJsonParser.normalizePlanStepStatus("cancelled"))
        assertEquals("pending", AgyJsonParser.normalizePlanStepStatus("pending"))
        assertEquals("pending", AgyJsonParser.normalizePlanStepStatus("unknown"))
        assertEquals("pending", AgyJsonParser.normalizePlanStepStatus(null))
    }

    @Test
    fun draftImageUriCodecRoundTripsDeduplicatesAndCaps() {
        val input = listOf(
            "  content://io.qzz.ifly.term.fileprovider/pasted_images/pasted_0123456789abcdef_11111111.png  ",
            "",
            "content://io.qzz.ifly.term.fileprovider/pasted_images/pasted_0123456789abcdef_11111111.png",
            "content://io.qzz.ifly.term.fileprovider/pasted_images/pasted_fedcba9876543210_22222222.jpg",
            "content://io.qzz.ifly.term.fileprovider/pasted_images/a\"b\\c.webp",
            "content://io.qzz.ifly.term.fileprovider/pasted_images/img4.png",
            "content://io.qzz.ifly.term.fileprovider/pasted_images/img5_overflow.png"
        )
        val encoded = DraftImageUriCodec.encode(input)
        val decoded = DraftImageUriCodec.decode(encoded)
        assertEquals(
            listOf(
                "content://io.qzz.ifly.term.fileprovider/pasted_images/pasted_0123456789abcdef_11111111.png",
                "content://io.qzz.ifly.term.fileprovider/pasted_images/pasted_fedcba9876543210_22222222.jpg",
                "content://io.qzz.ifly.term.fileprovider/pasted_images/a\"b\\c.webp",
                "content://io.qzz.ifly.term.fileprovider/pasted_images/img4.png"
            ),
            decoded
        )
    }

    @Test
    fun draftImageUriCodecRejectsMalformedAndControlChars() {
        assertEquals("", DraftImageUriCodec.encode(emptyList()))
        assertEquals("", DraftImageUriCodec.encode(listOf("   ", "bad\nuri", "bad\ruri", "bad\turi", "bad\u0007uri")))
        assertTrue(DraftImageUriCodec.decode(null).isEmpty())
        assertTrue(DraftImageUriCodec.decode("").isEmpty())
        assertTrue(DraftImageUriCodec.decode("[]").isEmpty())
        assertTrue(DraftImageUriCodec.decode("not-json").isEmpty())
        assertTrue(DraftImageUriCodec.decode("[\"unterminated").isEmpty())
        assertTrue(DraftImageUriCodec.decode("[\"a\"\"b\"]").isEmpty())
        assertTrue(DraftImageUriCodec.decode("[\"a\",,\"b\"]").isEmpty())
        assertTrue(DraftImageUriCodec.decode("[\"a\",]").isEmpty())
        assertTrue(DraftImageUriCodec.decode("[,\"a\"]").isEmpty())
        assertTrue(DraftImageUriCodec.decode("[\"bad\\u12\"]").isEmpty())
        assertEquals(
            listOf("content://a/b.png"),
            DraftImageUriCodec.decode("[\"content:\\/\\/a\\/b.png\"]")
        )
        assertEquals(
            listOf("content://a/A.png"),
            DraftImageUriCodec.decode("[\"content://a/\\u0041.png\"]")
        )
    }
}
