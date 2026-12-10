package com.philkes.notallyx.utils

import android.content.Context
import android.database.sqlite.SQLiteBlobTooBigException
import androidx.room.Room
import androidx.test.core.app.ApplicationProvider
import com.philkes.notallyx.data.NotallyDatabase
import com.philkes.notallyx.data.dao.BaseNoteDao
import com.philkes.notallyx.data.imports.google.GoogleKeepImporterTest.Companion.createBaseNote
import com.philkes.notallyx.data.model.FileAttachment
import com.philkes.notallyx.data.model.Reminder
import com.philkes.notallyx.data.model.SpanRepresentation
import com.philkes.notallyx.data.model.Type
import com.philkes.notallyx.test.createListItem
import java.util.Date
import kotlinx.coroutines.runBlocking
import org.assertj.core.api.Assertions.assertThat
import org.assertj.core.api.Assertions.assertThatThrownBy
import org.junit.After
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(manifest = Config.NONE, sdk = [35])
class NoteRepairUtilsDbTest {

    private lateinit var db: NotallyDatabase
    private lateinit var dao: BaseNoteDao

    @Before
    fun setUp() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        db =
            Room.inMemoryDatabaseBuilder(context, NotallyDatabase::class.java)
                .allowMainThreadQueries()
                .build()
        dao = db.getBaseNoteDao()
    }

    @After
    fun tearDown() {
        db.close()
    }

    private val image = FileAttachment("image.png", "image.png", "image/png")
    private val reminder = Reminder(1, Date(), null)

    @Test
    fun `a list too large to read is split into lists and keeps every item`() =
        runBlocking<Unit> {
            val bodies = List(3000) { "$it ".padEnd(1000, 'x') }
            val id =
                dao.insert(
                    createBaseNote(
                        title = "List",
                        type = Type.LIST,
                        items = bodies.map { createListItem(it) },
                        images = listOf(image),
                        reminders = listOf(reminder),
                    )
                )
            assertThatThrownBy { dao.get(id) }.isInstanceOf(SQLiteBlobTooBigException::class.java)

            NoteRepairUtils.splitOversizedRow(db, id)

            val notes = dao.getAll().sortedBy { it.id }
            assertThat(notes.size).isGreaterThan(1)
            assertThat(notes.first().id).isEqualTo(id)
            assertThat(notes.flatMap { it.items }.map { it.body }).isEqualTo(bodies)
            assertThat(notes.drop(1).map { it.title }).allMatch { it.startsWith("List (") }
            // The attachments and reminders stay with the first part only.
            assertThat(notes.first().images).containsExactly(image)
            assertThat(notes.first().reminders).containsExactly(reminder)
            assertThat(notes.drop(1)).allMatch { it.images.isEmpty() && it.reminders.isEmpty() }
        }

    @Test
    fun `a text too large to read is split into notes and keeps all text`() =
        runBlocking<Unit> {
            val body = (0 until 400_000).joinToString(" ") { "$it" }
            val id =
                dao.insert(
                    createBaseNote(
                        title = "Text",
                        body = body,
                        spans = listOf(SpanRepresentation(0, 5, bold = true)),
                    )
                )
            assertThatThrownBy { dao.get(id) }.isInstanceOf(SQLiteBlobTooBigException::class.java)

            NoteRepairUtils.splitOversizedRow(db, id)

            val notes = dao.getAll().sortedBy { it.id }
            assertThat(notes.size).isGreaterThan(1)
            val text = notes.joinToString("") { it.body.removeSuffix(NoteSplitUtils.LINK_TEXT) }
            assertThat(text).isEqualTo(body)
            assertThat(notes.first().spans).contains(SpanRepresentation(0, 5, bold = true))
        }
}
