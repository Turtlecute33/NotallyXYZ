package com.philkes.notallyx.data.dao

import android.content.Context
import androidx.room.Room
import androidx.test.core.app.ApplicationProvider
import com.philkes.notallyx.data.NotallyDatabase
import com.philkes.notallyx.data.imports.google.GoogleKeepImporterTest.Companion.createBaseNote
import com.philkes.notallyx.data.model.Folder
import com.philkes.notallyx.data.model.Label
import com.philkes.notallyx.data.model.Type
import com.philkes.notallyx.test.createListItem
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import org.assertj.core.api.Assertions.assertThat
import org.junit.After
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(manifest = Config.NONE, sdk = [35])
class BaseNoteDaoTest {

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

    @Test
    fun `labels with a slash, a quote or a backslash find their notes`() =
        runBlocking<Unit> {
            val labels = listOf("Work/Personal", "Say \"hi\"", "C:\\Temp")
            labels.forEach { label ->
                dao.insert(createBaseNote(title = label, labels = listOf(label)))
            }

            labels.forEach { label ->
                assertThat(dao.getByLabel(label).first().map { it.title }).containsExactly(label)
            }
        }

    @Test
    fun `a label is renamed and deleted in the notes that have it`() =
        runBlocking<Unit> {
            db.getLabelDao().insert(Label("Work/Personal", 0))
            val id = dao.insert(createBaseNote(labels = listOf("Work/Personal", "Other")))

            db.getCommonDao().updateLabel("Work/Personal", "Work/Home")
            assertThat(dao.get(id)!!.labels).containsExactlyInAnyOrder("Work/Home", "Other")

            db.getCommonDao().deleteLabel("Work/Home")
            assertThat(dao.get(id)!!.labels).containsExactly("Other")
        }

    @Test
    fun `search in a label shows only the notes of that label`() =
        runBlocking<Unit> {
            dao.insert(createBaseNote(title = "Plan A", labels = listOf("Important")))
            dao.insert(createBaseNote(title = "Plan B", labels = listOf("Unimportant")))

            val result = dao.getByKeyword("Plan", Folder.NOTES, "Important").first()

            assertThat(result.map { it.title }).containsExactly("Plan A")
        }

    @Test
    fun `search finds a list item with a slash`() =
        runBlocking<Unit> {
            dao.insert(
                createBaseNote(
                    title = "Links",
                    type = Type.LIST,
                    items = listOf(createListItem("https://example.org/a")),
                )
            )

            assertThat(dao.getByKeyword("example.org/a", Folder.NOTES, "").first()).hasSize(1)
            assertThat(dao.getByKeyword("example.org/a", Folder.NOTES, null).first()).hasSize(1)
        }

    @Test
    fun `checking an item from the widget sets its time and the time of the note`() =
        runBlocking<Unit> {
            val id =
                dao.insert(
                    createBaseNote(
                        type = Type.LIST,
                        modifiedTimestamp = 0L,
                        items = listOf(createListItem("A"), createListItem("B")),
                    )
                )

            dao.updateChecked(id, 1, true)

            val note = dao.get(id)!!
            assertThat(note.items[1].checked).isTrue()
            assertThat(note.items[1].checkedTimestamp).isNotNull()
            assertThat(note.items[0].checked).isFalse()
            assertThat(note.modifiedTimestamp).isGreaterThan(0L)
        }
}
