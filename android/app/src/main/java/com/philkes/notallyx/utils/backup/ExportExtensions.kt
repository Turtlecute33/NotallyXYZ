package com.philkes.notallyx.utils.backup

import android.Manifest
import android.app.Activity
import android.app.Application
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.ContextWrapper
import android.content.Intent
import android.content.pm.PackageManager
import android.database.sqlite.SQLiteDatabase
import android.net.Uri
import android.os.Build
import android.print.PdfPrintListener
import android.print.printPdf
import android.provider.OpenableColumns
import android.util.Log
import androidx.activity.result.ActivityResultLauncher
import androidx.core.app.NotificationCompat
import androidx.core.content.getSystemService
import androidx.core.net.toUri
import androidx.documentfile.provider.DocumentFile
import androidx.lifecycle.lifecycleScope
import androidx.work.Data
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ListenableWorker.Result
import androidx.work.PeriodicWorkRequest
import androidx.work.WorkInfo
import androidx.work.WorkManager
import com.philkes.notallyx.R
import com.philkes.notallyx.data.NotallyDatabase
import com.philkes.notallyx.data.NotallyDatabase.Companion.DATABASE_NAME
import com.philkes.notallyx.data.model.BaseNote
import com.philkes.notallyx.data.model.Converters
import com.philkes.notallyx.data.model.FileAttachment
import com.philkes.notallyx.data.model.toHtml
import com.philkes.notallyx.data.model.toJson
import com.philkes.notallyx.data.model.toMarkdown
import com.philkes.notallyx.data.model.toTxt
import com.philkes.notallyx.presentation.activity.main.MainActivity
import com.philkes.notallyx.presentation.activity.main.fragment.settings.SettingsFragment
import com.philkes.notallyx.presentation.getQuantityString
import com.philkes.notallyx.presentation.view.misc.Progress
import com.philkes.notallyx.presentation.viewmodel.ExportMimeType
import com.philkes.notallyx.presentation.viewmodel.preference.Constants.PASSWORD_EMPTY
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences.Companion.EMPTY_PATH
import com.philkes.notallyx.presentation.viewmodel.preference.ThreadLocalDateFormat
import com.philkes.notallyx.presentation.viewmodel.progress.BackupProgress
import com.philkes.notallyx.utils.MIME_TYPE_ZIP
import com.philkes.notallyx.utils.SUBFOLDER_AUDIOS
import com.philkes.notallyx.utils.SUBFOLDER_FILES
import com.philkes.notallyx.utils.SUBFOLDER_IMAGES
import com.philkes.notallyx.utils.ZipVerificationException
import com.philkes.notallyx.utils.copyToLarge
import com.philkes.notallyx.utils.createChannelIfNotExists
import com.philkes.notallyx.utils.createFileSafe
import com.philkes.notallyx.utils.createReportBugIntent
import com.philkes.notallyx.utils.getCurrentImagesDirectory
import com.philkes.notallyx.utils.getCurrentMediaRoot
import com.philkes.notallyx.utils.getDocumentFolder
import com.philkes.notallyx.utils.getExternalCrashesDirectory
import com.philkes.notallyx.utils.getLogFileUri
import com.philkes.notallyx.utils.keepOnlyNewest
import com.philkes.notallyx.utils.listZipFiles
import com.philkes.notallyx.utils.log
import com.philkes.notallyx.utils.md5Hash
import com.philkes.notallyx.utils.resolveAttachmentFile
import com.philkes.notallyx.utils.security.decryptDatabase
import com.philkes.notallyx.utils.security.getInitializedCipherForDecryption
import com.philkes.notallyx.utils.verify
import com.philkes.notallyx.utils.wrapWithChooser
import java.io.File
import java.io.File.createTempFile
import java.io.FileInputStream
import java.io.IOException
import java.io.OutputStreamWriter
import java.util.Date
import java.util.Locale
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.MainScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import net.lingala.zip4j.ZipFile
import net.lingala.zip4j.model.ZipParameters
import net.lingala.zip4j.model.enums.CompressionLevel
import net.lingala.zip4j.model.enums.EncryptionMethod

private const val TAG = "ExportExtensions"
private const val NOTIFICATION_CHANNEL_ID = "AutoBackups"
private const val NOTIFICATION_ID = 123412
private const val OUTPUT_DATA_BACKUP_URI = "backupUri"

const val AUTO_BACKUP_WORK_NAME = "com.philkes.notallyx.AutoBackupWork"
const val OUTPUT_DATA_EXCEPTION = "exception"

// One SimpleDateFormat per thread: it is not thread-safe, and logs are written from many threads.
val FILE_TIMESTAMP_FORMAT = ThreadLocalDateFormat("yyyy-MM-dd_HH_mm_ss_SSS", Locale.ENGLISH)
val LOG_DATE_FORMATTER = ThreadLocalDateFormat("yyyy-MM-dd HH:mm:ss", Locale.ENGLISH)

const val ON_SAVE_BACKUP_FILE = "NotallyX_AutoBackup"
const val PERIODIC_BACKUP_FILE_PREFIX = "NotallyX_Backup_"

private val periodicBackupMutex = Mutex()

suspend fun ContextWrapper.createBackup(): Result {
    return periodicBackupMutex.withLock {
        val app = applicationContext as Application
        val preferences = NotallyXPreferences.getInstance(app)
        val (_, maxBackups) = preferences.periodicBackups.value
        val path = preferences.backupsFolder.value

        if (path != EMPTY_PATH) {
            val uri = path.toUri()
            val folder =
                requireBackupFolder(
                    path,
                    "Periodic Backup failed, because auto-backup path '$path' is invalid",
                ) ?: return@withLock Result.success()
            var zipFile: DocumentFile? = null
            try {
                if (app.autoBackupsPaused(preferences.backupPassword.value)) {
                    return@withLock Result.success()
                }
                val backupFilePrefix = PERIODIC_BACKUP_FILE_PREFIX
                val name = "$backupFilePrefix${FILE_TIMESTAMP_FORMAT.format(Date())}"
                log(TAG, msg = "Creating '$uri/$name.zip'...")
                zipFile = folder.createFileSafe(MIME_TYPE_ZIP, name, ".zip")
                val zipUri = zipFile.uri
                val exportedNotes =
                    app.exportAsZip(zipUri, password = preferences.backupPassword.value)
                log(TAG, msg = "Exported $exportedNotes notes")
                val backupFiles = folder.listZipFiles(backupFilePrefix)
                log(TAG, msg = "Found ${backupFiles.size} backups")
                val backupsToBeDeleted = backupFiles.drop(maxBackups)
                if (backupsToBeDeleted.isNotEmpty()) {
                    log(
                        TAG,
                        msg =
                            "Deleting ${backupsToBeDeleted.size} oldest backups (maxBackups: $maxBackups): ${backupsToBeDeleted.joinToString { "'${it.name.toString()}'" }}",
                    )
                }
                backupsToBeDeleted.forEach {
                    if (it.exists()) {
                        it.delete()
                    }
                }
                log(TAG, msg = "Finished backup to '$zipUri'")
                preferences.periodicBackupLastExecution.save(Date().time)
                return@withLock Result.success(
                    Data.Builder().putString(OUTPUT_DATA_BACKUP_URI, zipUri.path!!).build()
                )
            } catch (e: Exception) {
                log(TAG, msg = "Failed creating backup to '$path'", throwable = e)
                // An empty or broken ZIP would count as the newest backup and push out a good one.
                runCatching { zipFile?.delete() }
                tryPostErrorNotification(e)
                return Result.success(
                    Data.Builder().putString(OUTPUT_DATA_EXCEPTION, e.message).build()
                )
            }
        }
        return@withLock Result.success()
    }
}

fun ContextWrapper.autoBackupOnSaveFileExists(backupPath: String): Boolean {
    val backupFolderFile = getDocumentFolder(backupPath.toUri())
    return backupFolderFile?.let {
        val autoBackupFile = it.findFile("$ON_SAVE_BACKUP_FILE.zip")
        autoBackupFile != null && autoBackupFile.exists()
    } ?: false
}

private val autoBackupOnSaveMutex = Mutex()

suspend fun ContextWrapper.autoBackupOnSave(
    backupPath: String,
    password: String,
    savedNote: BaseNote?,
) {
    return autoBackupOnSaveMutex.withLock {
        Log.d(
            TAG,
            "Starting Auto Backup${savedNote?.let { " for Note id: ${it.id}" } ?: ""}...",
        )
        val folder =
            requireBackupFolder(
                backupPath,
                "Auto backup on note save (${savedNote?.let { "id: '${savedNote.id}'" }}) failed, because auto-backup path '$backupPath' is invalid",
            ) ?: return@withLock
        try {
            if (autoBackupsPaused(password)) {
                return@withLock
            }
            // Always a full export: the saved note's files alone would miss the attachments of
            // other notes, for example of notes that came by sync. A corrupt ZIP is overwritten.
            val backupFile =
                folder.findFile("$ON_SAVE_BACKUP_FILE.zip")?.takeIf { it.exists() }
                    ?: folder.createFileSafe(MIME_TYPE_ZIP, ON_SAVE_BACKUP_FILE, ".zip")
            Log.d(TAG, "Creating full backup ${backupFile.uri}")
            exportAsZip(backupFile.uri, password = password)
            Log.d(TAG, "Finished full backup ${backupFile.uri}")
        } catch (e: Exception) {
            try {
                log(
                    TAG,
                    "Auto backup on note save (${savedNote?.let { "id: '${savedNote.id}'" }}) failed",
                    e,
                )
            } catch (logException: Exception) {
                tryPostErrorNotification(logException)
                return@withLock
            }
            tryPostErrorNotification(e)
        }
    }
}

/**
 * With database encryption on, a backup holds a decrypted copy of the database. Without a backup
 * password, that copy would be readable in the backups folder. Then the automatic backups are not
 * written and a notification asks for a password. A manual export is not affected.
 */
private fun ContextWrapper.autoBackupsPaused(password: String): Boolean {
    val preferences = NotallyXPreferences.getInstance(this)
    val paused =
        preferences.biometricLockEncryptsDb.value &&
            preferences.isLockEnabled &&
            (password == PASSWORD_EMPTY || password.isEmpty())
    if (paused) {
        log(
            TAG,
            msg = "Auto backup paused: the database is encrypted and the backup has no password",
        )
        tryPostAutoBackupsPausedNotification()
    }
    return paused
}

private fun ContextWrapper.tryPostAutoBackupsPausedNotification() {
    if (
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) !=
                PackageManager.PERMISSION_GRANTED
    ) {
        return
    }
    val manager = getSystemService<NotificationManager>() ?: return
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
        manager.createChannelIfNotExists(NOTIFICATION_CHANNEL_ID)
    }
    val openSettings =
        PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java).apply {
                putExtra(MainActivity.EXTRA_FRAGMENT_TO_OPEN, R.id.Settings)
            },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
    val message = getString(R.string.auto_backup_paused_message)
    val notification =
        NotificationCompat.Builder(this, NOTIFICATION_CHANNEL_ID)
            .setSmallIcon(R.drawable.error)
            .setContentTitle(getString(R.string.auto_backup_paused))
            .setContentText(message)
            .setStyle(NotificationCompat.BigTextStyle().bigText(message))
            .setPriority(NotificationCompat.PRIORITY_DEFAULT)
            .setContentIntent(openSettings)
            .setAutoCancel(true)
            .setOnlyAlertOnce(true)
            .addAction(R.drawable.settings, getString(R.string.settings), openSettings)
            .build()
    manager.notify(NOTIFICATION_ID, notification)
}

private fun ContextWrapper.requireBackupFolder(path: String, msg: String): DocumentFile? {
    return try {
        val uri = path.toUri()
        val folder = getDocumentFolder(uri)
        if (folder == null || !folder.exists()) {
            log(TAG, msg = msg)
            tryPostErrorNotification(BackupFolderNotExistsException(path))
            return null
        }
        folder
    } catch (e: Exception) {
        log(TAG, msg = msg, throwable = e)
        tryPostErrorNotification(BackupFolderNotExistsException(path, e))
        return null
    }
}

suspend fun ContextWrapper.checkBackupOnSave(
    preferences: NotallyXPreferences,
    note: BaseNote? = null,
    forceFullBackup: Boolean = false,
) {
    if (preferences.backupOnSave.value) {
        val backupPath = preferences.backupsFolder.value
        if (backupPath != EMPTY_PATH) {
            if (forceFullBackup) {
                deleteModifiedNoteBackup(backupPath)
            }
            MainScope().launch {
                withContext(Dispatchers.IO) {
                    val password = preferences.backupPasswordOrNull() ?: return@withContext
                    autoBackupOnSave(backupPath, password, note)
                }
            }
            println()
        }
    }
}

fun ContextWrapper.deleteModifiedNoteBackup(backupPath: String) {
    getDocumentFolder(backupPath.toUri())?.findFile("$ON_SAVE_BACKUP_FILE.zip")?.delete()
}

fun ContextWrapper.modifiedNoteBackupExists(backupPath: String): Boolean {
    return getDocumentFolder(backupPath.toUri())?.findFile("$ON_SAVE_BACKUP_FILE.zip")?.exists()
        ?: false
}

typealias NotesAndAttachments = Pair<Int, Int>

suspend fun ContextWrapper.exportRawDatabase(fileUri: Uri) {
    val (_, databaseCopy) = copyDatabase()
    try {
        SQLiteDatabase.openDatabase(databaseCopy.path, null, SQLiteDatabase.OPEN_READONLY).use {
            database ->
            database
                .rawQuery(
                    "SELECT name FROM sqlite_master WHERE type='table' AND name=?",
                    arrayOf("BaseNote"),
                )
                .use { cursor ->
                    if (cursor.count < 1) {
                        throw IOException("Database does not contain 'BaseNote' table!")
                    }
                }
        }
        val outputStream =
            contentResolver.openOutputStream(fileUri)
                ?: throw IOException("Failed to open output stream for $fileUri")
        outputStream.use { outputStream ->
            FileInputStream(databaseCopy).use { inputStream ->
                inputStream.copyToLarge(outputStream)
                outputStream.flush()
            }
        }
    } finally {
        // Also after an error: the copy can be a decrypted copy of the database.
        databaseCopy.delete()
    }
    contentResolver.query(fileUri, null, null, null, null)?.use { cursor ->
        val sizeIndex = cursor.getColumnIndex(OpenableColumns.SIZE)
        if (cursor.moveToFirst()) {
            if (cursor.getLong(sizeIndex) <= 0) {
                throw IOException("Exported Raw Database file is empty!")
            }
        }
    }
}

suspend fun ContextWrapper.exportAsZip(
    fileUri: Uri,
    compress: Boolean = false,
    password: String = PASSWORD_EMPTY,
    backupProgress: MutableStateFlow<Progress?>? = null,
    retryOnFail: Boolean = true,
): NotesAndAttachments {
    backupProgress?.value = BackupProgress(indeterminate = true)
    val tempFile = createTempFile("export", "tmp", cacheDir)
    var databaseCopy: File? = null
    try {
        // An empty password is no password: zip4j cannot encrypt with it.
        val encrypt = password != PASSWORD_EMPTY && password.isNotEmpty()
        val zipFile = ZipFile(tempFile, if (encrypt) password.toCharArray() else null)
        val zipParameters =
            ZipParameters().apply {
                isEncryptFiles = encrypt
                if (!compress) {
                    compressionLevel = CompressionLevel.NO_COMPRESSION
                }
                if (isEncryptFiles) {
                    encryptionMethod = EncryptionMethod.AES
                }
            }

        val (databaseOriginal, copy) = copyDatabase()
        databaseCopy = copy
        zipFile.addFile(copy, zipParameters.copy(DATABASE_NAME))

        val totalNotes = databaseOriginal.getBaseNoteDao().count()
        val images = databaseOriginal.getBaseNoteDao().getAllImages().toFileAttachments()
        val files = databaseOriginal.getBaseNoteDao().getAllFiles().toFileAttachments()
        // One entry per note: count the recordings, not the notes.
        val audios =
            databaseOriginal.getBaseNoteDao().getAllAudios().flatMap { Converters.jsonToAudios(it) }
        val totalAttachments = images.count() + files.count() + audios.size
        backupProgress?.value =
            BackupProgress(
                0,
                totalAttachments,
                countSuffix = getQuantityString(R.plurals.attachments, totalAttachments),
            )

        val counter = AtomicInteger(0)
        val missingAttachments = ArrayList<String>()
        images.export(
            zipFile,
            zipParameters,
            SUBFOLDER_IMAGES,
            this,
            backupProgress,
            totalAttachments,
            counter,
            missingAttachments,
        )
        files.export(
            zipFile,
            zipParameters,
            SUBFOLDER_FILES,
            this,
            backupProgress,
            totalAttachments,
            counter,
            missingAttachments,
        )
        audios.forEach { audio ->
            try {
                if (
                    !backupAttachmentFile(
                        this,
                        zipFile,
                        zipParameters,
                        SUBFOLDER_AUDIOS,
                        audio.name,
                    )
                ) {
                    missingAttachments.add("Audio: ${audio.name}")
                }
            } catch (exception: Exception) {
                log(TAG, throwable = exception)
            } finally {
                backupProgress?.value =
                    BackupProgress(
                        counter.incrementAndGet(),
                        totalAttachments,
                        countSuffix = getQuantityString(R.plurals.attachments, totalAttachments),
                    )
            }
        }
        try {
            zipFile.verify(copy)
        } catch (e: ZipVerificationException) {
            log(TAG, throwable = e)
            if (retryOnFail) {
                zipFile.file.delete()
                log(TAG, stackTrace = "Retrying to export ZIP to $fileUri...")
                return exportAsZip(fileUri, compress, password, backupProgress, false)
            } else {
                throw IOException(
                    "exportAsZip failed because created '${zipFile.file}' is not a valid ZIP!"
                )
            }
        }
        // "wt": backup on save writes over the last ZIP, which can be larger. Some document
        // providers do not truncate in mode "w", so old bytes would stay at the end of the file.
        val output =
            runCatching { contentResolver.openOutputStream(fileUri, "wt") }.getOrNull()
                ?: contentResolver.openOutputStream(fileUri)
        output?.use { outputStream ->
            FileInputStream(zipFile.file).use { inputStream ->
                inputStream.copyToLarge(outputStream)
                outputStream.flush()
            }
        }
        // Guard against null/IO issues when immediately reopening fileUri via SAF
        val sourceMd5 = runCatching { zipFile.file.md5Hash() }.getOrNull()
        val targetMd5 = runCatching { md5Hash(fileUri) }.getOrNull()
        if (sourceMd5 == null || targetMd5 == null || !targetMd5.contentEquals(sourceMd5)) {
            log(TAG, stackTrace = "Exported zipFile '$fileUri' has wrong MD5 hash!")
            if (retryOnFail) {
                // The retry writes the same file again: it must not be deleted before.
                zipFile.file.delete()
                log(TAG, stackTrace = "Retrying to export ZIP to $fileUri...")
                return exportAsZip(fileUri, compress, password, backupProgress, false)
            } else {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                    try {
                        contentResolver.delete(fileUri, null)
                    } catch (e: Exception) {
                        log(TAG, msg = "Deleting $fileUri failed", throwable = e)
                    }
                }
                throw IOException(
                    "exportAsZip failed because created '$fileUri' has wrong or unverifiable MD5 hash!"
                )
            }
        }
        zipFile.file.delete()
        backupProgress?.value = BackupProgress(inProgress = false)
        // Post skipped attachments notification if any were missing
        if (missingAttachments.isNotEmpty()) {
            postSkippedAttachmentsNotification(missingAttachments)
        }
        return Pair(totalNotes, totalAttachments)
    } finally {
        tempFile.delete()
        // Also after an error: the copy can be a decrypted copy of the database.
        databaseCopy?.delete()
    }
}

suspend fun ContextWrapper.copyDatabase(
    decrypt: Boolean = true,
    suffix: String = "",
): Pair<NotallyDatabase, File> {
    val database = NotallyDatabase.getDatabase(this@copyDatabase).value
    database!!.checkpoint()
    val preferences = NotallyXPreferences.getInstance(this)
    val databaseFile = NotallyDatabase.getCurrentDatabaseFile(this)
    return if (decrypt && preferences.biometricLockEncryptsDb.value && preferences.isLockEnabled) {
        val initializationVector =
            requireNotNull(preferences.iv.value) {
                "IV cannot be null when decrypting database for backup export"
            }
        val cipher = getInitializedCipherForDecryption(iv = initializationVector)
        val passphrase = cipher.doFinal(preferences.databaseEncryptionKey.value)
        val decryptedFile =
            withContext(Dispatchers.IO) { createTempFile(DATABASE_NAME, suffix, cacheDir) }
        decryptDatabase(this, passphrase, databaseFile, decryptedFile)
        Pair(database, decryptedFile)
    } else {
        val dbFile = withContext(Dispatchers.IO) { createTempFile(DATABASE_NAME, suffix, cacheDir) }
        databaseFile.copyToLarge(dbFile, overwrite = true)
        Pair(database, dbFile)
    }
}

private fun List<String>.toFileAttachments(): Sequence<FileAttachment> {
    return asSequence().flatMap { string -> Converters.jsonToFiles(string) }
}

private fun Sequence<FileAttachment>.export(
    zipFile: ZipFile,
    zipParameters: ZipParameters,
    subfolder: String,
    context: ContextWrapper,
    backupProgress: MutableStateFlow<Progress?>?,
    total: Int,
    counter: AtomicInteger,
    missingDisplayNames: MutableList<String>,
) {
    forEach { file ->
        try {
            if (!backupAttachmentFile(context, zipFile, zipParameters, subfolder, file.localName)) {
                val typePrefix =
                    when (subfolder) {
                        SUBFOLDER_IMAGES -> "Image"
                        SUBFOLDER_FILES -> "File"
                        else -> subfolder
                    }
                val display = file.originalName.ifBlank { file.localName }
                missingDisplayNames.add("$typePrefix: $display")
            }
        } catch (exception: Exception) {
            context.log(TAG, throwable = exception)
        } finally {
            backupProgress?.value =
                BackupProgress(
                    counter.incrementAndGet(),
                    total,
                    countSuffix = context.getQuantityString(R.plurals.attachments, total),
                )
        }
    }
}

fun WorkInfo.PeriodicityInfo.isEqualTo(value: Long, unit: TimeUnit): Boolean {
    return repeatIntervalMillis == unit.toMillis(value)
}

fun List<WorkInfo>.containsNonCancelled(): Boolean = any { it.state != WorkInfo.State.CANCELLED }

fun WorkManager.cancelAutoBackup() {
    Log.d(TAG, "Cancelling auto backup work")
    cancelUniqueWork(AUTO_BACKUP_WORK_NAME)
}

fun WorkManager.updateAutoBackup(workInfos: List<WorkInfo>, autoBackPeriodInDays: Long) {
    Log.d(TAG, "Updating auto backup schedule for period: $autoBackPeriodInDays days")
    val workInfoId = workInfos.first().id
    val updatedWorkRequest =
        PeriodicWorkRequest.Builder(
                AutoBackupWorker::class.java,
                autoBackPeriodInDays.toLong(),
                TimeUnit.DAYS,
            )
            .setId(workInfoId)
            .build()
    updateWork(updatedWorkRequest)
}

fun WorkManager.scheduleAutoBackup(context: ContextWrapper, periodInDays: Long) {
    Log.d(TAG, "Scheduling auto backup for period: $periodInDays days")
    val request =
        PeriodicWorkRequest.Builder(AutoBackupWorker::class.java, periodInDays, TimeUnit.DAYS)
            .build()
    try {
        enqueueUniquePeriodicWork(AUTO_BACKUP_WORK_NAME, ExistingPeriodicWorkPolicy.UPDATE, request)
    } catch (e: IllegalStateException) {
        // only happens in Unit-Tests
        context.log(TAG, "Scheduling auto backup failed", throwable = e)
    }
}

// Try to backup attachment by resolving it according to current/private/public directories.
// Returns true if the file was found and added to the zip, false if missing.
private fun backupAttachmentFile(
    context: ContextWrapper,
    zipFile: ZipFile,
    zipParameters: ZipParameters,
    folder: String,
    name: String,
): Boolean {
    val file = context.resolveAttachmentFile(folder, name)
    return if (file != null && file.exists()) {
        zipFile.addFile(file, zipParameters.copy("$folder/$name"))
        true
    } else {
        false
    }
}

private fun ContextWrapper.postSkippedAttachmentsNotification(missingAttachments: List<String>) {
    getSystemService<NotificationManager>()?.let { manager ->
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            manager.createChannelIfNotExists(NOTIFICATION_CHANNEL_ID)
        }
        val maxToShow = 10
        val lines = missingAttachments.take(maxToShow)
        val more = missingAttachments.size - lines.size
        val bigText = buildString {
            append(getString(R.string.auto_backup_skipped_files, missingAttachments.size))
            append(" (${getCurrentMediaRoot()})")
            append('\n')
            lines.forEachIndexed { idx, name ->
                if (idx > 0) append('\n')
                append("• ")
                append(name)
            }
            if (more > 0) {
                append('\n')
                append("+")
                append(more)
                append(" …")
            }
        }

        val cleanupIntent =
            Intent(this, CleanupMissingAttachmentsReceiver::class.java).apply {
                action = CleanupMissingAttachmentsReceiver.ACTION_CLEANUP_MISSING_ATTACHMENTS
            }
        val cleanupPendingIntent =
            PendingIntent.getBroadcast(
                this,
                0,
                cleanupIntent,
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
            )

        val builder =
            NotificationCompat.Builder(this, NOTIFICATION_CHANNEL_ID)
                .setSmallIcon(R.drawable.export)
                .setContentTitle(getString(R.string.backup))
                .setContentText(
                    getString(R.string.auto_backup_skipped_files, missingAttachments.size) +
                        " (${getCurrentMediaRoot()})"
                )
                .setStyle(NotificationCompat.BigTextStyle().bigText(bigText))
                .setPriority(NotificationCompat.PRIORITY_DEFAULT)
        // With sync, the missing files can still arrive: do not offer to remove them.
        if (!isSyncSetUp()) {
            builder.addAction(
                R.drawable.delete,
                getString(R.string.clean_up),
                cleanupPendingIntent,
            )
        }
        manager.notify(NOTIFICATION_ID + 1, builder.build())
    }
}

private fun ZipParameters.copy(fileNameInZip: String? = this.fileNameInZip): ZipParameters {
    return ZipParameters(this).apply { this@apply.fileNameInZip = fileNameInZip }
}

fun exportPdfFileFolder(
    app: ContextWrapper,
    note: BaseNote,
    folder: DocumentFile,
    fileName: String = note.title,
    pdfPrintListener: PdfPrintListener? = null,
    progress: MutableStateFlow<Progress?>? = null,
    counter: AtomicInteger? = null,
    total: Int? = null,
    duplicateFileCount: Int = 1,
) {
    val validFileName = fileName.ifBlank { app.getString(R.string.note) }
    val filePath = "$validFileName.${ExportMimeType.PDF.fileExtension}"
    if (folder.findFile(filePath)?.exists() == true) {
        val duplicateFileName =
            findFreeDuplicateFileName(folder, validFileName, ExportMimeType.PDF.fileExtension)
        return exportPdfFileFolder(
            app,
            note,
            folder,
            duplicateFileName,
            pdfPrintListener,
            progress,
            counter,
            total,
            duplicateFileCount + 1,
        )
    }
    folder
        .createFileSafe(
            ExportMimeType.PDF.mimeType,
            validFileName,
            ".${ExportMimeType.PDF.fileExtension}",
        )
        .let { exportPdfFile(app, note, it, progress, counter, total, pdfPrintListener) }
}

fun exportPdfFile(
    app: ContextWrapper,
    note: BaseNote,
    outputFile: DocumentFile,
    progress: MutableStateFlow<Progress?>? = null,
    counter: AtomicInteger? = null,
    total: Int? = null,
    pdfPrintListener: PdfPrintListener? = null,
) {
    // Each export has its own temporary file: several notes are printed at the same time.
    val exportedFolder = File(app.cacheDir, "exported").apply { mkdirs() }
    val temp = File.createTempFile("note", ".pdf", exportedFolder)
    val html =
        note.toHtml(
            NotallyXPreferences.getInstance(app).showDateCreated(),
            app.getCurrentImagesDirectory(),
        )
    app.printPdf(
        DocumentFile.fromFile(temp),
        html,
        object : PdfPrintListener {
            override fun onSuccess(file: DocumentFile) {
                try {
                    // "t": an existing file is emptied first, so no old bytes stay at its end.
                    app.contentResolver.openOutputStream(outputFile.uri, "wt")?.use { outStream ->
                        temp.inputStream().use { it.copyTo(outStream) }
                    }
                } finally {
                    temp.delete()
                }
                if (progress != null) {
                    progress.value =
                        BackupProgress(current = counter!!.incrementAndGet(), total = total!!)
                    if (counter.get() == total) {
                        pdfPrintListener?.onSuccess(outputFile)
                    }
                } else {
                    pdfPrintListener?.onSuccess(outputFile)
                }
            }

            override fun onFailure(message: CharSequence?) {
                temp.delete()
                pdfPrintListener?.onFailure(message)
            }
        },
    )
}

suspend fun exportPlainTextFileFolder(
    app: ContextWrapper,
    note: BaseNote,
    exportType: ExportMimeType,
    folder: DocumentFile,
    fileName: String = note.title,
    progress: MutableStateFlow<Progress?>? = null,
    counter: AtomicInteger? = null,
    total: Int? = null,
    duplicateFileCount: Int = 1,
): DocumentFile? {
    val validFileName = fileName.ifBlank { app.getString(R.string.note) }
    if (folder.findFile("$validFileName.${exportType.fileExtension}")?.exists() == true) {
        val duplicateFileName =
            findFreeDuplicateFileName(folder, validFileName, exportType.fileExtension)
        return exportPlainTextFileFolder(
            app,
            note,
            exportType,
            folder,
            duplicateFileName,
            progress,
            counter,
            total,
            duplicateFileCount + 1,
        )
    }
    return withContext(Dispatchers.IO) {
        val file =
            folder
                .createFileSafe(exportType.mimeType, validFileName, ".${exportType.fileExtension}")
                .let {
                    exportPlainTextFile(app, note, it, exportType)
                    it
                }
        progress?.value = BackupProgress(current = counter!!.incrementAndGet(), total = total!!)
        return@withContext file
    }
}

fun exportPlainTextFile(
    app: ContextWrapper,
    note: BaseNote,
    outputFile: DocumentFile,
    exportType: ExportMimeType,
) {
    app.contentResolver.openOutputStream(outputFile.uri)?.use { stream ->
        OutputStreamWriter(stream).use { writer ->
            writer.write(
                when (exportType) {
                    ExportMimeType.TXT ->
                        note.toTxt(includeTitle = false, includeCreationDate = false)

                    ExportMimeType.JSON -> note.toJson()
                    ExportMimeType.HTML ->
                        note.toHtml(
                            NotallyXPreferences.getInstance(app).showDateCreated(),
                            app.getCurrentImagesDirectory(),
                        )

                    ExportMimeType.MD -> note.toMarkdown()
                    else -> TODO("Unsupported MimeType for Export: $exportType")
                }
            )
        }
    }
}

private fun findFreeDuplicateFileName(
    folder: DocumentFile,
    fileName: String,
    fileExtension: String,
): String {
    val existingNames = folder.listFiles().mapNotNull { it.name }.toSet()
    if ("$fileName.$fileExtension" !in existingNames) return fileName

    var index = 0
    var newName: String

    do {
        index++
        newName = "$fileName ($index).$fileExtension"
    } while (newName in existingNames)

    return "$fileName ($index)"
}

fun Context.exportPreferences(preferences: NotallyXPreferences, uri: Uri): Boolean {
    try {
        contentResolver.openOutputStream(uri)?.use {
            it.write(preferences.toJsonString().toByteArray())
        } ?: return false
        return true
    } catch (e: IOException) {
        if (this is ContextWrapper) {
            log(TAG, throwable = e)
        } else {
            Log.e(TAG, "Export preferences failed", e)
        }
        return false
    }
}

private fun ContextWrapper.tryPostErrorNotification(e: Throwable) {
    fun postErrorNotification(e: Throwable) {
        getSystemService<NotificationManager>()?.let { manager ->
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                manager.createChannelIfNotExists(NOTIFICATION_CHANNEL_ID)
            }
            val bugIntent =
                try {
                    createReportBugIntent(
                        e.stackTraceToString(),
                        title = "Auto Backup failed",
                        body = "Error occurred during auto backup, see logs below",
                    )
                } catch (e: IllegalArgumentException) {
                    createReportBugIntent(
                        stackTrace =
                            "PLEASE PASTE YOUR NOTALLYX LOGS FILE CONTENT HERE (Error Notification -> 'View Logs')",
                        title = "Auto Backup failed",
                        body = "Error occurred during auto backup, see logs below.",
                    )
                }
            val notificationBuilder =
                NotificationCompat.Builder(this, NOTIFICATION_CHANNEL_ID)
                    .setSmallIcon(R.drawable.error)
                    .setContentTitle(getString(R.string.auto_backup_failed))
                    .setPriority(NotificationCompat.PRIORITY_DEFAULT)
                    .setStyle(
                        NotificationCompat.BigTextStyle()
                            .bigText(
                                getString(
                                    R.string.auto_backup_error_message,
                                    "${e.javaClass.simpleName}: ${e.localizedMessage}",
                                )
                            )
                    )
                    .addAction(
                        R.drawable.settings,
                        getString(R.string.settings),
                        PendingIntent.getActivity(
                            this,
                            0,
                            Intent(this, MainActivity::class.java).apply {
                                putExtra(MainActivity.EXTRA_FRAGMENT_TO_OPEN, R.id.Settings)
                            },
                            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
                        ),
                    )
                    .addAction(
                        R.drawable.error,
                        getString(R.string.report_bug),
                        PendingIntent.getActivity(
                            this,
                            0,
                            bugIntent,
                            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
                        ),
                    )
                    .addAction(
                        R.drawable.text_file,
                        getString(R.string.view_logs),
                        PendingIntent.getActivity(
                            this,
                            0,
                            Intent(Intent.ACTION_VIEW).apply {
                                setDataAndType(getLogFileUri(), "text/plain")
                                flags = Intent.FLAG_GRANT_READ_URI_PERMISSION
                            },
                            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
                        ),
                    )

            // Add a "Select Folder" button if the error is about a missing folder
            if (e is BackupFolderNotExistsException) {
                notificationBuilder.addAction(
                    R.drawable.settings,
                    getString(R.string.choose_folder),
                    PendingIntent.getActivity(
                        this,
                        0,
                        Intent(this, MainActivity::class.java).apply {
                            putExtra(MainActivity.EXTRA_FRAGMENT_TO_OPEN, R.id.Settings)
                            putExtra(SettingsFragment.EXTRA_SHOW_IMPORT_BACKUPS_FOLDER, true)
                        },
                        PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
                    ),
                )
            }

            manager.notify(NOTIFICATION_ID, notificationBuilder.build())
        }
    }
    // Before Android 13 there is no notification permission: checkSelfPermission denies it.
    if (
        Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU ||
            checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) ==
                PackageManager.PERMISSION_GRANTED
    ) {
        postErrorNotification(e)
    }
}

fun MainActivity.exportNotes(
    notes: Collection<BaseNote>,
    mimeType: ExportMimeType,
    exportToFileResultLauncher: ActivityResultLauncher<Intent>,
    exportToFolderResultLauncher: ActivityResultLauncher<Intent>,
) {
    if (notes.size == 1) {
        exportNote(notes.first(), mimeType, exportToFileResultLauncher)
    } else {
        lifecycleScope.launch {
            val intent =
                Intent(Intent.ACTION_OPEN_DOCUMENT_TREE)
                    .apply { addCategory(Intent.CATEGORY_DEFAULT) }
                    .wrapWithChooser(this@exportNotes)
            exportToFolderResultLauncher.launch(intent)
        }
    }
}

fun Activity.exportNote(
    note: BaseNote,
    mimeType: ExportMimeType,
    exportToFileResultLauncher: ActivityResultLauncher<Intent>,
) {
    val suggestedName =
        (note.title.ifBlank { getString(R.string.note) }) + "." + mimeType.fileExtension
    val intent =
        Intent(Intent.ACTION_CREATE_DOCUMENT)
            .apply {
                type = mimeType.mimeType
                addCategory(Intent.CATEGORY_OPENABLE)
                putExtra(Intent.EXTRA_TITLE, suggestedName)
            }
            .wrapWithChooser(this)
    exportToFileResultLauncher.launch(intent)
}

fun ContextWrapper.backupDatabaseFiles(date: Date = Date()): File? {
    val timestamp = FILE_TIMESTAMP_FORMAT.format(date)
    val crashesDir =
        try {
            getExternalCrashesDirectory()
        } catch (_: Exception) {
            File(filesDir, "crashes").apply { mkdirs() }
        }
    val targetDir = File(crashesDir, timestamp).apply { mkdirs() }
    log(TAG, "Backing up raw database files to '$targetDir'")
    val externalCopySuccess =
        copyFiles(
            NotallyDatabase.getExternalDatabaseFiles(this),
            File(targetDir, "external").apply { mkdirs() },
        )
    val internalCopySuccess =
        copyFiles(
            NotallyDatabase.getInternalDatabaseFiles(this),
            File(targetDir, "internal").apply { mkdirs() },
        )
    keepOnlyNewest(crashesDir, 20)
    return if (externalCopySuccess && internalCopySuccess) targetDir else null
}

private fun ContextWrapper.copyFiles(sourceFiles: List<File>, targetDir: File): Boolean {
    var success = true
    sourceFiles.forEach { sourceFile ->
        if (sourceFile.exists()) {
            try {
                val destination = File(targetDir, sourceFile.name)
                log(TAG, msg = "Copying file '${sourceFile.path}' to '${destination.path}'...")
                sourceFile.copyTo(destination, overwrite = true)
            } catch (e: Exception) {
                log(TAG, msg = "Failed to copy file '${sourceFile.path}'", throwable = e)
                success = false
            }
        }
    }
    return success
}
