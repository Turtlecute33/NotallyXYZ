package com.philkes.notallyx.presentation.activity.note

import android.content.Intent
import android.os.Looper.getMainLooper
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.philkes.notallyx.data.ShadowContextImplMedia
import com.philkes.notallyx.data.imports.google.GoogleKeepImporterTest.Companion.createBaseNote
import com.philkes.notallyx.data.model.FileAttachment
import com.philkes.notallyx.presentation.activity.note.EditActivity.Companion.EXTRA_SELECTED_BASE_NOTE
import com.philkes.notallyx.test.FakeAndroidKeyStore
import com.philkes.notallyx.test.context
import com.philkes.notallyx.test.database
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.BeforeClass
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.SQLiteMode

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], shadows = [ShadowContextImplMedia::class])
@SQLiteMode(SQLiteMode.Mode.NATIVE)
class ViewImageActivityTest {

    @Test
    fun `starting again does not add the menu again`() {
        val images =
            listOf(
                FileAttachment("a.jpg", "a.jpg", "image/jpeg"),
                FileAttachment("b.jpg", "b.jpg", "image/jpeg"),
            )
        val id = runBlocking { database.getBaseNoteDao().insert(createBaseNote(images = images)) }
        val intent =
            Intent(context, ViewImageActivity::class.java).putExtra(EXTRA_SELECTED_BASE_NOTE, id)
        val controller = Robolectric.buildActivity(ViewImageActivity::class.java, intent)
        controller.setup()
        val activity = controller.get()
        idleUntil { activity.binding.MainListView.adapter != null }
        val menuSize = activity.binding.Toolbar.menu.size()

        // As when the user comes back from the share sheet or the file picker.
        controller.pause().stop().restart().start().resume()
        // Time for a read of the images that a new start could do.
        idleFor(500)

        assertEquals(3, menuSize)
        assertEquals(menuSize, activity.binding.Toolbar.menu.size())
    }

    private fun idleFor(milliseconds: Long) {
        val end = System.currentTimeMillis() + milliseconds
        while (System.currentTimeMillis() < end) {
            shadowOf(getMainLooper()).idle()
            Thread.sleep(10)
        }
    }

    private fun idleUntil(condition: () -> Boolean) {
        val end = System.currentTimeMillis() + 5_000
        do {
            shadowOf(getMainLooper()).idle()
            if (condition()) return
            Thread.sleep(10)
        } while (System.currentTimeMillis() < end)
        throw AssertionError("Condition not met in time")
    }

    companion object {
        @JvmStatic
        @BeforeClass
        fun beforeClass() {
            FakeAndroidKeyStore.setup
        }
    }
}
