package com.philkes.notallyx.utils

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import androidx.work.ListenableWorker
import com.philkes.notallyx.data.NotallyDatabase
import com.philkes.notallyx.data.imports.google.GoogleKeepImporterTest.Companion.createBaseNote
import com.philkes.notallyx.data.model.Folder
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences
import com.philkes.notallyx.test.FakeAndroidKeyStore
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(manifest = Config.NONE, sdk = [35])
class AutoRemoveDeletedNotesTest {

    private lateinit var app: Application

    @Before
    fun setUp() {
        app = ApplicationProvider.getApplicationContext()
        FakeAndroidKeyStore.setup
        reset()
    }

    @After
    fun tearDown() {
        reset()
    }

    /** Other tests close the shared test database: use a new one, and leave none behind. */
    private fun reset() {
        NotallyDatabase.clearInstance()
        NotallyDatabase::class
            .java
            .getDeclaredField("testInstance")
            .apply { isAccessible = true }
            .set(null, null)
        NotallyXPreferences.clearInstance()
    }

    /** More ids than SQLite allows in one query (999 on Android 11 and older, 32766 here). */
    @Test
    fun `removes more deleted notes than one query can hold`() = runBlocking {
        val preferences = NotallyXPreferences.getInstance(app)
        preferences.autoRemoveDeletedNotesAfterDays.save(1)
        val dao = NotallyDatabase.getDatabase(app).value!!.getBaseNoteDao()
        dao.insert(
            List(33_000) {
                createBaseNote(folder = Folder.DELETED, timestamp = 0L, modifiedTimestamp = 0L)
            }
        )

        assertEquals(ListenableWorker.Result.success(), app.removeOldDeletedNotes(preferences))

        assertEquals(0, dao.count())
    }
}
