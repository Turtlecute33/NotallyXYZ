package com.philkes.notallyx.presentation.view.note.audio

import android.app.Application
import android.graphics.Bitmap
import android.graphics.Canvas
import android.view.LayoutInflater
import android.view.View.MeasureSpec
import androidx.appcompat.view.ContextThemeWrapper
import androidx.test.core.app.ApplicationProvider
import com.philkes.notallyx.R
import com.philkes.notallyx.databinding.ActivityPlayAudioBinding
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class AudioControlViewTest {

    @Test
    fun anAudioOfDurationZeroCanBeShown() {
        val context =
            ContextThemeWrapper(
                ApplicationProvider.getApplicationContext<Application>(),
                R.style.AppTheme,
            )
        val binding = ActivityPlayAudioBinding.inflate(LayoutInflater.from(context))

        // Audio imported from Google Keep has the duration 0.
        binding.AudioControlView.setDuration(0L)

        // The Slider checks its values when it draws.
        val root = binding.root
        root.measure(
            MeasureSpec.makeMeasureSpec(1080, MeasureSpec.EXACTLY),
            MeasureSpec.makeMeasureSpec(1920, MeasureSpec.EXACTLY),
        )
        root.layout(0, 0, 1080, 1920)
        root.draw(Canvas(Bitmap.createBitmap(1080, 1920, Bitmap.Config.ARGB_8888)))
    }
}
