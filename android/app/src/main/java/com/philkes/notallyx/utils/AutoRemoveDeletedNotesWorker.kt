package com.philkes.notallyx.utils

import android.content.Context
import android.content.ContextWrapper
import android.util.Log
import androidx.work.CoroutineWorker
import androidx.work.ListenableWorker
import androidx.work.WorkerParameters
import com.philkes.notallyx.data.NotallyDatabase
import com.philkes.notallyx.data.dao.MAX_QUERY_IDS
import com.philkes.notallyx.data.model.Converters
import com.philkes.notallyx.presentation.format
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences
import java.util.Date
import kotlin.collections.isNotEmpty

class AutoRemoveDeletedNotesWorker(context: Context, params: WorkerParameters) :
    CoroutineWorker(context, params) {

    override suspend fun doWork(): Result {
        val app = applicationContext as ContextWrapper
        return app.removeOldDeletedNotes(NotallyXPreferences.getInstance(app))
    }

    companion object {
        const val TAG = "AutoRemoveDeletedNotes"
    }
}

private const val ONE_DAY_MILLIS = 24 * 60 * 60 * 1000L

suspend fun ContextWrapper.removeOldDeletedNotes(
    preferences: NotallyXPreferences
): ListenableWorker.Result {
    val days = preferences.autoRemoveDeletedNotesAfterDays.value
    if (days <= 0) return ListenableWorker.Result.success()

    val now = System.currentTimeMillis()
    val before = now - (days * ONE_DAY_MILLIS)

    Log.d(
        AutoRemoveDeletedNotesWorker.TAG,
        "Removing notes that have been deleted for $days days or more (since: ${Date(before).format()})",
    )

    val database =
        NotallyDatabase.getDatabase(this@removeOldDeletedNotes).value
            ?: return ListenableWorker.Result.failure()
    val baseNoteDao = database.getBaseNoteDao()

    return try {
        val ids = baseNoteDao.getDeletedNoteIdsOlderThan(before)
        if (ids.isNotEmpty()) {
            // Android 11 and older allow at most 999 values in one query.
            val chunks = ids.toList().chunked(MAX_QUERY_IDS).map { it.toLongArray() }
            val imageStrings = chunks.flatMap { baseNoteDao.getImages(it) }
            val fileStrings = chunks.flatMap { baseNoteDao.getFiles(it) }
            val audioStrings = chunks.flatMap { baseNoteDao.getAudios(it) }

            val images = imageStrings.flatMap { json -> Converters.jsonToFiles(json) }
            val files = fileStrings.flatMap { json -> Converters.jsonToFiles(json) }
            val audios = audioStrings.flatMap { json -> Converters.jsonToAudios(json) }

            chunks.forEach { baseNoteDao.delete(it) }
            deleteAttachments(images + files + audios, ids)
            log(
                AutoRemoveDeletedNotesWorker.TAG,
                msg = "Auto removed ${ids.size} deleted notes after $days days",
            )
        }
        ListenableWorker.Result.success()
    } catch (e: Exception) {
        log(
            AutoRemoveDeletedNotesWorker.TAG,
            msg = "Auto remove deleted notes after $days days failed",
            throwable = e,
        )
        ListenableWorker.Result.failure()
    }
}
