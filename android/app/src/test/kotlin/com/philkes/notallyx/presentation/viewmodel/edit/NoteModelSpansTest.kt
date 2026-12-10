package com.philkes.notallyx.presentation.viewmodel.edit

import android.app.Application
import android.graphics.Typeface
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.style.StyleSpan
import androidx.test.core.app.ApplicationProvider
import com.philkes.notallyx.data.model.SpanRepresentation
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences
import kotlin.random.Random
import org.assertj.core.api.Assertions.assertThat
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(manifest = Config.NONE, sdk = [35])
class NoteModelSpansTest {

    @Test
    fun boldItalicTextKeepsBothStylesOnSave() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val model = NoteModel(app, NotallyXPreferences.getInstance(app))
        model.body =
            SpannableStringBuilder("Hello").apply {
                setSpan(StyleSpan(Typeface.BOLD_ITALIC), 0, 5, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
            }

        assertThat(model.getBaseNote().spans)
            .containsExactly(SpanRepresentation(0, 5, bold = true, italic = true))
    }

    @Test
    fun mergeOfSpansWithTheSameRangeGivesTheSameResultAsBefore() {
        val random = Random(1)
        repeat(2_000) {
            // Few ranges, so that many spans have the same range. Distinct, as from a set.
            val input =
                List(random.nextInt(0, 25)) {
                        val start = random.nextInt(0, 5)
                        val link = random.nextBoolean()
                        SpanRepresentation(
                            start,
                            start + random.nextInt(1, 3),
                            bold = random.nextBoolean(),
                            link = link,
                            linkData = if (link) "https://${random.nextInt(0, 3)}" else null,
                            italic = random.nextBoolean(),
                            monospace = random.nextBoolean(),
                            strikethrough = random.nextBoolean(),
                        )
                    }
                    .distinct()

            val expected = mergeOnePairAtATime(ArrayList(input.map { it.copy() }))
            val actual = mergeSpansWithSameRange(input.map { it.copy() })

            assertThat(actual).containsExactlyElementsOf(expected)
        }
    }

    @Test
    fun mergeOfManySpansWithTheSameRange() {
        val input =
            (0 until 20_000).flatMap {
                listOf(
                    SpanRepresentation(it, it + 1, bold = true),
                    SpanRepresentation(it, it + 1, italic = true),
                )
            }

        val merged = mergeSpansWithSameRange(input)

        assertThat(merged).hasSize(20_000)
        assertThat(merged).allMatch { it.bold && it.italic }
    }

    /** The merge as it was before: one pair at a time, from the start again after each. */
    private fun mergeOnePairAtATime(
        representations: ArrayList<SpanRepresentation>
    ): ArrayList<SpanRepresentation> {
        representations.forEachIndexed { index, representation ->
            val match = representations.find { it.isEqualInSize(representation) }
            if (match != null && representations.indexOf(match) != index) {
                if (match.bold) representation.bold = true
                if (match.link) {
                    representation.link = true
                    representation.linkData = match.linkData
                }
                if (match.italic) representation.italic = true
                if (match.monospace) representation.monospace = true
                if (match.strikethrough) representation.strikethrough = true
                val copy = ArrayList(representations)
                copy[index] = representation
                copy.remove(match)
                return mergeOnePairAtATime(copy)
            }
        }
        return representations
    }
}
