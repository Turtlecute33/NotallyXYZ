package com.philkes.notallyx.presentation.activity.main

import android.os.Looper.getMainLooper
import androidx.test.ext.junit.runners.AndroidJUnit4
import com.philkes.notallyx.data.ShadowContextImplMedia
import com.philkes.notallyx.presentation.viewmodel.main.fragment.NotesFragmentViewModel
import com.philkes.notallyx.test.FakeAndroidKeyStore
import kotlinx.coroutines.flow.MutableStateFlow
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
class MainActivityCollectorsTest {

    @Test
    fun `starting again does not add a collector of the selection count`() {
        val controller = Robolectric.buildActivity(MainActivity::class.java)
        controller.setup()
        idleFor(500)
        val count = notesModelOf(controller.get()).actionMode.count as MutableStateFlow<Int>
        val collectors = count.subscriptionCount.value

        // As when the user comes back from a note.
        repeat(3) {
            controller.pause().stop().restart().start().resume()
            idleFor(100)
        }

        assertEquals(collectors, count.subscriptionCount.value)
    }

    /** The model is private in MainActivity. */
    private fun notesModelOf(activity: MainActivity): NotesFragmentViewModel {
        val delegate =
            MainActivity::class
                .java
                .getDeclaredField("notallyFragmentModel\$delegate")
                .apply { isAccessible = true }
                .get(activity) as Lazy<*>
        return delegate.value as NotesFragmentViewModel
    }

    private fun idleFor(milliseconds: Long) {
        val end = System.currentTimeMillis() + milliseconds
        while (System.currentTimeMillis() < end) {
            shadowOf(getMainLooper()).idle()
            Thread.sleep(10)
        }
    }

    companion object {
        @JvmStatic
        @BeforeClass
        fun beforeClass() {
            FakeAndroidKeyStore.setup
        }
    }
}
