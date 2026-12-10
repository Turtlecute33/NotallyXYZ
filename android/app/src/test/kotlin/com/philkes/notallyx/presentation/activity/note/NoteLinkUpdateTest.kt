package com.philkes.notallyx.presentation.activity.note

import android.app.Activity
import android.content.Intent
import android.os.Looper.getMainLooper
import android.text.style.URLSpan
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.philkes.notallyx.data.ShadowContextImplMedia
import com.philkes.notallyx.data.imports.google.GoogleKeepImporterTest.Companion.createBaseNote
import com.philkes.notallyx.data.model.SpanRepresentation
import com.philkes.notallyx.data.model.Type
import com.philkes.notallyx.data.model.createNoteUrl
import com.philkes.notallyx.presentation.activity.note.EditActivity.Companion.EXTRA_SELECTED_BASE_NOTE
import com.philkes.notallyx.presentation.activity.note.PickNoteActivity.Companion.EXTRA_PICKED_NOTE_ID
import com.philkes.notallyx.presentation.activity.note.PickNoteActivity.Companion.EXTRA_PICKED_NOTE_TITLE
import com.philkes.notallyx.presentation.activity.note.PickNoteActivity.Companion.EXTRA_PICKED_NOTE_TYPE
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
class NoteLinkUpdateTest {

    @Test
    fun `a note picked after a rotation in the picker updates the link`() {
        val dao = database.getBaseNoteDao()
        val oldTarget = runBlocking { dao.insert(createBaseNote(title = "Old")) }
        val newTarget = runBlocking { dao.insert(createBaseNote(title = "New")) }
        val oldUrl = oldTarget.createNoteUrl(Type.NOTE)
        val id = runBlocking {
            dao.insert(
                createBaseNote(
                    title = "Text",
                    body = "See Old",
                    spans = listOf(SpanRepresentation(4, 7, link = true, linkData = oldUrl)),
                )
            )
        }
        val intent =
            Intent(context, EditNoteActivity::class.java).putExtra(EXTRA_SELECTED_BASE_NOTE, id)
        val controller = Robolectric.buildActivity(EditNoteActivity::class.java, intent)
        controller.setup()
        idleUntil { controller.get().notallyModel.originalNote != null }
        val activity = controller.get()
        val link = activity.links().single()
        actionHandlerOf(activity).updateNoteLink(link)
        val request = shadowOf(activity).nextStartedActivityForResult

        // The user turns the device while the picker is open, then picks a note.
        controller.recreate()
        idleUntil { controller.get().notallyModel.originalNote != null }
        val result =
            Intent()
                .putExtra(EXTRA_PICKED_NOTE_ID, newTarget)
                .putExtra(EXTRA_PICKED_NOTE_TITLE, "New")
                .putExtra(EXTRA_PICKED_NOTE_TYPE, Type.NOTE.name)
        controller
            .get()
            .activityResultRegistry
            .dispatchResult(request.requestCode, Activity.RESULT_OK, result)
        shadowOf(getMainLooper()).idle()

        val body = controller.get().binding.EnterBody
        assertEquals("See New", body.text.toString())
        assertEquals(
            listOf(newTarget.createNoteUrl(Type.NOTE)),
            controller.get().links().map { it.url },
        )
    }

    private fun EditActivity.links(): List<URLSpan> {
        val text = binding.EnterBody.text!!
        return text.getSpans(0, text.length, URLSpan::class.java).toList()
    }

    /** The handler is protected in EditActivity. */
    private fun actionHandlerOf(activity: EditActivity): NoteActionHandler =
        EditActivity::class
            .java
            .getDeclaredMethod("getActionHandler")
            .apply { isAccessible = true }
            .invoke(activity) as NoteActionHandler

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
