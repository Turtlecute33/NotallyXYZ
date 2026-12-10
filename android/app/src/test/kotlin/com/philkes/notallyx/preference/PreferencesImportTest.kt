package com.philkes.notallyx.preference

import android.app.Application
import android.net.Uri
import androidx.test.core.app.ApplicationProvider
import com.philkes.notallyx.data.model.Type
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences
import com.philkes.notallyx.test.FakeAndroidKeyStore
import java.io.File
import org.assertj.core.api.Assertions.assertThat
import org.junit.After
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(manifest = Config.NONE, sdk = [35])
class PreferencesImportTest {

    private lateinit var application: Application
    private lateinit var preferences: NotallyXPreferences

    @Before
    fun setUp() {
        FakeAndroidKeyStore.setup
        application = ApplicationProvider.getApplicationContext()
        androidx.preference.PreferenceManager.getDefaultSharedPreferences(application)
            .edit()
            .clear()
            .commit()
        NotallyXPreferences.clearInstance()
        preferences = NotallyXPreferences.getInstance(application)
    }

    @After
    fun tearDown() {
        NotallyXPreferences.clearInstance()
    }

    @Test
    fun `exported settings are imported with their types`() {
        preferences.textSizeNoteEditor.save(20f)
        preferences.textSizeOverview.save(14f)
        preferences.periodicBackupLastExecution.save(-1L)
        preferences.updateWidget(5, 3L, Type.NOTE)
        preferences.setDataSchemaId(3)
        val file = File(application.cacheDir, "settings.json")
        file.writeText(preferences.toJsonString())

        preferences.textSizeNoteEditor.save(16f)
        preferences.deleteWidget(5)
        preferences.setDataSchemaId(1)
        assertThat(preferences.import(application, Uri.fromFile(file))).isTrue()

        // A float or long read as an int threw a ClassCastException at each start.
        assertThat(preferences.textSizeNoteEditor.getFreshValue()).isEqualTo(20f)
        assertThat(preferences.textSizeOverview.getFreshValue()).isEqualTo(14f)
        assertThat(preferences.periodicBackupLastExecution.getFreshValue()).isEqualTo(-1L)
        // The widgets and the data schema of this device stay.
        assertThat(preferences.getWidgetData(5)).isEqualTo(0L)
        assertThat(preferences.dataSchemaId.getFreshValue()).isEqualTo(1)
        file.delete()
    }
}
