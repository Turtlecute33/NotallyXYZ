package com.philkes.notallyx.presentation.activity.note.reminders

import android.Manifest
import android.app.Application
import android.content.Intent
import android.os.Looper.getMainLooper
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.google.android.material.datepicker.MaterialDatePicker
import com.philkes.notallyx.data.ShadowContextImplMedia
import com.philkes.notallyx.data.imports.google.GoogleKeepImporterTest.Companion.createBaseNote
import com.philkes.notallyx.test.FakeAndroidKeyStore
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
import org.robolectric.shadows.ShadowAlarmManager

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], shadows = [ShadowContextImplMedia::class])
@SQLiteMode(SQLiteMode.Mode.NATIVE)
class RemindersActivityPickerTest {

    @Test
    fun `after a rotation only one date picker is open`() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        ShadowAlarmManager.setCanScheduleExactAlarms(true)
        val id = runBlocking { database.getBaseNoteDao().insert(createBaseNote()) }
        val intent =
            Intent(app, RemindersActivity::class.java).putExtra(RemindersActivity.NOTE_ID, id)
        val controller = Robolectric.buildActivity(RemindersActivity::class.java, intent)
        controller.setup()
        // A note without reminders opens the date picker.
        idleUntil { controller.get().datePickers().size == 1 }

        controller.recreate()
        idleFor(500)

        assertEquals(1, controller.get().datePickers().size)
    }

    private fun RemindersActivity.datePickers() =
        supportFragmentManager.fragments.filterIsInstance<MaterialDatePicker<*>>()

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
