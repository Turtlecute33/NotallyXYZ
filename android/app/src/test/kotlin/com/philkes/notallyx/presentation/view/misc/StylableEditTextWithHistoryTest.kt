package com.philkes.notallyx.presentation.view.misc

import android.app.Application
import android.graphics.Typeface
import android.text.style.StyleSpan
import android.text.style.URLSpan
import androidx.test.core.app.ApplicationProvider
import org.assertj.core.api.Assertions.assertThat
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class StylableEditTextWithHistoryTest {

    private fun createEditText(): StylableEditTextWithHistory {
        val context = ApplicationProvider.getApplicationContext<Application>()
        return StylableEditTextWithHistory(context, Robolectric.buildAttributeSet().build())
    }

    private fun StylableEditTextWithHistory.styleRanges(): List<Pair<Int, Int>> {
        val text = text!!
        return text
            .getSpans(0, text.length, StyleSpan::class.java)
            .map { text.getSpanStart(it) to text.getSpanEnd(it) }
            .sortedBy { it.first }
    }

    @Test
    fun aLinkAddedWithoutFocusGoesToTheEnd() {
        val editText = createEditText()
        editText.setText("Hello")

        editText.addSpans("Link", listOf(URLSpan("note://1")), pushChange = false)

        val text = editText.text!!
        assertThat(text.toString()).isEqualTo("HelloLink")
        val span = text.getSpans(0, text.length, URLSpan::class.java).single()
        assertThat(text.getSpanStart(span) to text.getSpanEnd(span)).isEqualTo(5 to 9)
    }

    @Test
    fun clearingBoldInTheMiddleKeepsTheBoldOnBothSides() {
        val editText = createEditText()
        editText.setText("Hello world")
        editText.applySpan(StyleSpan(Typeface.BOLD), 0, 11, pushChange = false)

        editText.clearFormatting(4, 7, StylableEditTextWithHistory.TextStyleType.BOLD)

        assertThat(editText.styleRanges()).containsExactly(0 to 4, 7 to 11)
    }

    @Test
    fun boldOnASelectionMadeBackwards() {
        val editText = createEditText()
        editText.setText("Hello")
        // As after Shift+Left: the selection starts after its end.
        editText.setSelection(4, 1)

        editText.applySpan(StyleSpan(Typeface.BOLD), pushChange = false)

        assertThat(editText.styleRanges()).containsExactly(1 to 4)
        assertThat(editText.getSelectionText()).isEqualTo("ell")
    }

    @Test
    fun aSearchResultOutsideOfTheTextIsNotSelected() {
        val editText = createEditText()
        editText.setText("Hello")

        assertThat(editText.select(2, 50)).isNull()
    }
}
