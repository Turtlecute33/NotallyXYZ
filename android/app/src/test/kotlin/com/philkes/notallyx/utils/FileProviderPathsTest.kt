package com.philkes.notallyx.utils

import android.content.ContextWrapper
import android.net.Uri
import androidx.test.core.app.ApplicationProvider
import com.philkes.notallyx.R
import org.assertj.core.api.Assertions.assertThat
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.xmlpull.v1.XmlPullParser

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class FileProviderPathsTest {

    private val context = ApplicationProvider.getApplicationContext<ContextWrapper>()

    /**
     * FileProvider keeps one folder per name: a second "logs" replaced the private logs folder, so
     * a log file there could not be shared.
     */
    @Test
    fun `every FileProvider path has its own name`() {
        val names = mutableListOf<String>()
        context.resources.getXml(R.xml.provider_paths).use { parser ->
            while (parser.next() != XmlPullParser.END_DOCUMENT) {
                if (parser.eventType == XmlPullParser.START_TAG && parser.name != "paths") {
                    names.add(parser.getAttributeValue(null, "name"))
                }
            }
        }

        assertThat(names).isNotEmpty.doesNotHaveDuplicates()
    }

    @Test
    fun `a file without extension in its path takes the extension of its type`() {
        val (mimeType, extension) =
            context.contentResolver.determineMimeTypeAndExtension(
                Uri.parse("content://media/external/file/1234"),
                "application/pdf",
            )

        assertThat(mimeType).isEqualTo("application/pdf")
        assertThat(extension).doesNotContain("1234")
    }
}
