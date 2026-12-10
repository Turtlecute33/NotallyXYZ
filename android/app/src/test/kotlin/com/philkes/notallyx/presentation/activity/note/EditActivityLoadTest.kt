package com.philkes.notallyx.presentation.activity.note

import android.content.Intent
import android.os.Looper.getMainLooper
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.philkes.notallyx.data.ShadowContextImplMedia
import com.philkes.notallyx.data.imports.google.GoogleKeepImporterTest.Companion.createBaseNote
import com.philkes.notallyx.data.model.Type
import com.philkes.notallyx.presentation.activity.note.EditActivity.Companion.EXTRA_SELECTED_BASE_NOTE
import com.philkes.notallyx.test.FakeAndroidKeyStore
import com.philkes.notallyx.test.context
import com.philkes.notallyx.test.createListItem
import com.philkes.notallyx.test.database
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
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
class EditActivityLoadTest {

    @Test
    fun `Back before the list is loaded keeps the note`() {
        val id = insertList()
        val controller = Robolectric.buildActivity(EditListActivity::class.java, intent(id))
        // Only onCreate: the note is read on another thread, the main looper has not run the rest.
        controller.create()
        assertNull(controller.get().notallyModel.originalNote)

        controller.get().finish()
        idleUntil { controller.get().isFinishing }

        assertEquals(listOf("A", "B"), database.getBaseNoteDao().get(id)!!.items.map { it.body })
    }

    @Test
    fun `rotation before the list is loaded opens the same note`() {
        val id = insertList()
        val controller = Robolectric.buildActivity(EditListActivity::class.java, intent(id))
        controller.create()
        assertNull(controller.get().notallyModel.originalNote)

        controller.recreate()
        idleUntil { controller.get().notallyModel.originalNote != null }

        assertEquals(id, controller.get().notallyModel.id)
        assertEquals(listOf("A", "B"), controller.get().notallyModel.items.map { it.body })
    }

    @Test
    fun `rotation before the text note is loaded opens the same note`() {
        val id = runBlocking {
            database.getBaseNoteDao().insert(createBaseNote(title = "Text", body = "Hello world"))
        }
        val intent =
            Intent(context, EditNoteActivity::class.java).putExtra(EXTRA_SELECTED_BASE_NOTE, id)
        val controller = Robolectric.buildActivity(EditNoteActivity::class.java, intent)
        controller.create()
        assertNull(controller.get().notallyModel.originalNote)

        controller.recreate()
        idleUntil { controller.get().notallyModel.originalNote != null }

        assertEquals(id, controller.get().notallyModel.id)
        assertEquals("Hello world", controller.get().notallyModel.body.toString())
    }

    @Test
    fun `convert to a text note does not keep the items of the list`() {
        val id = insertList()
        val controller = Robolectric.buildActivity(EditListActivity::class.java, intent(id))
        controller.setup()
        val activity = controller.get()
        idleUntil { activity.notallyModel.originalNote != null }

        // The steps of NoteActionHandler.convertTo.
        activity.updateModel()
        runBlocking { activity.notallyModel.convertTo(Type.NOTE) }
        activity.finish()
        idleUntil { activity.isFinishing }

        val note = database.getBaseNoteDao().get(id)!!
        assertEquals(Type.NOTE, note.type)
        assertEquals("A\nB", note.body)
        assertTrue(note.items.isEmpty())
    }

    private fun insertList(): Long = runBlocking {
        database
            .getBaseNoteDao()
            .insert(
                createBaseNote(
                    type = Type.LIST,
                    title = "List",
                    items = listOf(createListItem("A", order = 0), createListItem("B", order = 1)),
                )
            )
    }

    private fun intent(id: Long) =
        Intent(context, EditListActivity::class.java).putExtra(EXTRA_SELECTED_BASE_NOTE, id)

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
