package com.philkes.notallyx.utils

import android.content.Context
import android.content.ContextWrapper
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.media.MediaMetadataRetriever
import android.net.Uri
import android.os.Build
import android.util.Log
import androidx.core.net.toUri
import com.philkes.notallyx.data.NotallyDatabase
import com.philkes.notallyx.data.NotallyDatabase.Companion.DATABASE_NAME
import com.philkes.notallyx.data.model.Attachment
import com.philkes.notallyx.data.model.Audio
import com.philkes.notallyx.data.model.BaseNote
import com.philkes.notallyx.data.model.Converters
import com.philkes.notallyx.data.model.FileAttachment
import com.philkes.notallyx.data.model.isImage
import com.philkes.notallyx.presentation.showToast
import com.philkes.notallyx.presentation.view.misc.Progress
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences
import com.philkes.notallyx.presentation.viewmodel.progress.DeleteAttachmentProgress
import com.philkes.notallyx.presentation.widget.WidgetProvider
import java.io.File
import java.io.FileFilter
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.URLConnection
import java.nio.file.FileAlreadyExistsException
import java.nio.file.Files
import java.security.MessageDigest
import java.util.zip.CRC32
import kotlin.collections.map
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import net.lingala.zip4j.ZipFile
import net.lingala.zip4j.model.FileHeader

private const val TAG = "IO"

const val SUBFOLDER_IMAGES = "Images"
const val SUBFOLDER_FILES = "Files"
const val SUBFOLDER_AUDIOS = "Audios"
const val SUBFOLDER_CRASHES = "Crashes"
const val SUBFOLDER_BACKUPS = "Backups"

private fun ContextWrapper.getExternalImagesDirectory() =
    getExternalMediaDirectory(SUBFOLDER_IMAGES)

private fun ContextWrapper.getExternalAudioDirectory() = getExternalMediaDirectory(SUBFOLDER_AUDIOS)

private fun ContextWrapper.getExternalFilesDirectory() = getExternalMediaDirectory(SUBFOLDER_FILES)

fun ContextWrapper.getExternalCrashesDirectory() = getExternalMediaDirectory(SUBFOLDER_CRASHES)

fun ContextWrapper.getExternalBackupsDirectory() = getExternalMediaDirectory(SUBFOLDER_BACKUPS)

// Private (internal) storage roots for attachments when biometric lock is enabled and
// dataInPublicFolder is disabled.
fun ContextWrapper.getPrivateAttachmentsRoot(): File {
    val root = File(filesDir, "attachments")
    if (!root.exists()) root.mkdir()
    return root
}

fun ContextWrapper.getPrivateImagesDirectory(): File {
    val dir = File(getPrivateAttachmentsRoot(), SUBFOLDER_IMAGES)
    if (!dir.exists()) dir.mkdir()
    return dir
}

fun ContextWrapper.getPrivateFilesDirectory(): File {
    val dir = File(getPrivateAttachmentsRoot(), SUBFOLDER_FILES)
    if (!dir.exists()) dir.mkdir()
    return dir
}

fun ContextWrapper.getPrivateAudioDirectory(): File {
    val dir = File(getPrivateAttachmentsRoot(), SUBFOLDER_AUDIOS)
    if (!dir.exists()) dir.mkdir()
    return dir
}

private fun ContextWrapper.isDataInPublicEnabled(): Boolean {
    return NotallyXPreferences.getInstance(this).dataInPublicFolder.value
}

fun ContextWrapper.getCurrentImagesDirectory(): File {
    return if (isDataInPublicEnabled()) getExternalImagesDirectory()
    else getPrivateImagesDirectory()
}

fun ContextWrapper.getCurrentFilesDirectory(): File {
    return if (isDataInPublicEnabled()) getExternalFilesDirectory() else getPrivateFilesDirectory()
}

fun ContextWrapper.getCurrentAudioDirectory(): File {
    return if (isDataInPublicEnabled()) getExternalAudioDirectory() else getPrivateAudioDirectory()
}

fun ContextWrapper.getCurrentMediaRoot(): File {
    return if (isDataInPublicEnabled()) getExternalMediaDirectory() else getPrivateAttachmentsRoot()
}

/** The folder of the other storage mode, or null if there is no public folder. */
fun ContextWrapper.getAlternateImagesDirectory(): File? {
    return if (isDataInPublicEnabled()) getPrivateImagesDirectory()
    else runCatching { getExternalImagesDirectory() }.getOrNull()
}

fun ContextWrapper.getAlternateFilesDirectory(): File? {
    return if (isDataInPublicEnabled()) getPrivateFilesDirectory()
    else runCatching { getExternalFilesDirectory() }.getOrNull()
}

fun ContextWrapper.getAlternateAudioDirectory(): File? {
    return if (isDataInPublicEnabled()) getPrivateAudioDirectory()
    else runCatching { getExternalAudioDirectory() }.getOrNull()
}

/**
 * Resolve an attachment file location by checking the current-mode directory first, then fallback.
 */
fun ContextWrapper.resolveAttachmentFile(subfolder: String, localName: String): File? {
    val current =
        when (subfolder) {
            SUBFOLDER_IMAGES -> getCurrentImagesDirectory()
            SUBFOLDER_FILES -> getCurrentFilesDirectory()
            SUBFOLDER_AUDIOS -> getCurrentAudioDirectory()
            else -> null
        }
    val inCurrent = current?.let { File(it, localName) }
    if (inCurrent != null && inCurrent.exists()) return inCurrent
    val alt =
        when (subfolder) {
            SUBFOLDER_IMAGES -> getAlternateImagesDirectory()
            SUBFOLDER_FILES -> getAlternateFilesDirectory()
            SUBFOLDER_AUDIOS -> getAlternateAudioDirectory()
            else -> null
        }
    val inAlt = alt?.let { File(it, localName) }
    if (inAlt != null && inAlt.exists()) return inAlt
    return inCurrent ?: inAlt
}

/**
 * Move all attachment files between public and private storage to match current mode. If
 * [toPrivate] is true, move from external app media to private dirs; else the opposite.
 *
 * @return Pair of moved and failed file counts
 */
fun ContextWrapper.migrateAllAttachments(toPrivate: Boolean): Pair<Int, Int> {
    var moved = 0
    var failed = 0
    val sources = listOf(SUBFOLDER_IMAGES, SUBFOLDER_FILES, SUBFOLDER_AUDIOS)
    sources.forEach { sub ->
        val (srcRoot, dstRoot) =
            if (toPrivate) {
                val src =
                    when (sub) {
                        SUBFOLDER_IMAGES -> getExternalImagesDirectory()
                        SUBFOLDER_FILES -> getExternalFilesDirectory()
                        SUBFOLDER_AUDIOS -> getExternalAudioDirectory()
                        else -> null
                    }
                val dst =
                    when (sub) {
                        SUBFOLDER_IMAGES -> getPrivateImagesDirectory()
                        SUBFOLDER_FILES -> getPrivateFilesDirectory()
                        SUBFOLDER_AUDIOS -> getPrivateAudioDirectory()
                        else -> null
                    }
                Pair(src, dst)
            } else {
                val src =
                    when (sub) {
                        SUBFOLDER_IMAGES -> getPrivateImagesDirectory()
                        SUBFOLDER_FILES -> getPrivateFilesDirectory()
                        SUBFOLDER_AUDIOS -> getPrivateAudioDirectory()
                        else -> null
                    }
                val dst =
                    when (sub) {
                        SUBFOLDER_IMAGES -> getExternalImagesDirectory()
                        SUBFOLDER_FILES -> getExternalFilesDirectory()
                        SUBFOLDER_AUDIOS -> getExternalAudioDirectory()
                        else -> null
                    }
                Pair(src, dst)
            }
        if (srcRoot == null || dstRoot == null) return@forEach
        srcRoot.listFiles()?.forEach { file ->
            try {
                val target = File(dstRoot, file.name)
                file.copyTo(target, overwrite = true)
                if (file.delete()) {
                    moved++
                } else {
                    // try overwrite move on legacy devices
                    //                    if (file.renameTo(target)) moved++ else failed++
                    failed++
                }
            } catch (t: Throwable) {
                Log.e(
                    TAG,
                    "Failed to move '${file.absolutePath}' to ${if(toPrivate) "private" else "public"} folder '${dstRoot.absolutePath}'",
                    t,
                )
                failed++
            }
        }
    }
    return Pair(moved, failed)
}

/**
 * In private storage: the external cache can be missing, and other apps can read it on old Android.
 */
fun Context.getTempAudioFile(): File {
    return File(cacheDir, "Temp.m4a")
}

fun Context.openExternalMediaFolder(folderFile: File) {
    if (!folderFile.exists()) {
        folderFile.mkdirs()
    }
    try {
        viewFile(getUriForFile(folderFile), "vnd.android.document/directory")
    } catch (e: Exception) {
        Log.e(TAG, "Failed to open external media folder", e)
        showToast(com.philkes.notallyx.R.string.cant_open_link)
    }
}

fun InputStream.copyToFile(destination: File) {
    val output = FileOutputStream(destination)
    copyToLarge(output)
    close()
    output.close()
    Log.d(TAG, "Copied InputStream to '${destination.absolutePath}'")
}

fun File.write(bytes: ByteArray) {
    outputStream().use { outputStream -> outputStream.write(bytes) }
    Log.d(TAG, "Wrote ${bytes.size} bytes to '${this.absolutePath}'")
}

fun File.rename(newName: String): Boolean {
    return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
        val source = toPath()
        val destination = source.resolveSibling(newName)
        Files.move(source, destination)
        true // If move failed, an exception would have been thrown
    } else {
        val destination = resolveSibling(newName)
        renameTo(destination)
    }
}

fun File.clearDirectory() {
    val files = listFiles()
    if (files != null) {
        for (file in files) {
            file.delete()
        }
    }
}

fun File.decodeToBitmap(): Bitmap? {
    val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    return BitmapFactory.decodeFile(absolutePath, options)
}

fun File.isAudioFile(context: Context): Boolean {
    val retriever = MediaMetadataRetriever()
    return try {
        retriever.setDataSource(context, toUri()) // Try to set the file path
        val hasAudio = retriever.extractMetadata(MediaMetadataRetriever.METADATA_KEY_HAS_AUDIO)
        val duration = retriever.extractMetadata(MediaMetadataRetriever.METADATA_KEY_DURATION)
        val mimeType = retriever.extractMetadata(MediaMetadataRetriever.METADATA_KEY_MIMETYPE)
        mimeType != null && hasAudio != null ||
            duration != null // If it has audio metadata, it's a valid audio file
    } catch (e: Exception) {
        false // An exception means it’s not a valid audio file
    } finally {
        retriever.release() // Always release retriever to free resources
    }
}

fun File.toRelativePathFrom(baseFolderName: String): String {
    val parentFolderIndex = absolutePath.indexOf("/$baseFolderName/")
    if (parentFolderIndex == -1) {
        return name
    }
    val relativePath = absolutePath.substring(parentFolderIndex + baseFolderName.length + 2)
    return relativePath.trimStart(File.separatorChar)
}

fun File.recreateDir(): File {
    if (exists()) {
        deleteRecursively()
    }
    mkdirs()
    return this
}

private const val BUFFER_SIZE = 512 * 1024

fun File.copyToLarge(
    target: File,
    overwrite: Boolean = false,
    bufferSize: Int = BUFFER_SIZE,
    deleteSourceFile: Boolean = false,
): File {
    return copyTo(target = target, overwrite = overwrite, bufferSize = bufferSize).also {
        if (deleteSourceFile) {
            try {
                if (!this.delete()) {
                    Log.w(
                        TAG,
                        "Failed to delete file: '${this.absolutePath}' after copying to '${target.absolutePath}'",
                    )
                }
            } catch (e: Exception) {
                Log.w(
                    TAG,
                    "Failed to delete file: '${this.absolutePath}' after copying to '${target.absolutePath}'",
                    e,
                )
            }
        }
    }
}

fun File.moveAllFiles(to: File) {
    if (!exists() || !isDirectory) return

    if (!to.exists()) {
        to.mkdirs()
    }

    listFiles()?.forEach { file ->
        val targetFile = File(to, file.name)
        file.renameTo(targetFile)
    }
}

fun InputStream.copyToLarge(target: OutputStream, bufferSize: Int = BUFFER_SIZE): Long {
    return copyTo(out = target, bufferSize = bufferSize)
}

fun ContextWrapper.deleteAttachments(
    notes: Collection<BaseNote>,
    progress: StateFlow<Progress?>? = null,
) {
    val attachments = ArrayList<Attachment>()
    notes.forEach { note ->
        attachments.addAll(note.images)
        attachments.addAll(note.files)
        attachments.addAll(note.audios)
    }
    deleteAttachments(attachments, notes.map { it.id }.toLongArray(), progress)
}

/**
 * Deletes the files of [attachments], except files that notes other than [ids] still use: conflict
 * copies of sync and duplicated notes share the files of the original note.
 *
 * @param ids the notes that are deleted, or null.
 */
fun ContextWrapper.deleteAttachments(
    attachments: Collection<Attachment>,
    ids: LongArray? = null,
    progress: StateFlow<Progress?>? = null,
) {
    if (attachments.isNotEmpty()) {
        (progress as? MutableStateFlow<Progress?>)?.value =
            DeleteAttachmentProgress(0, attachments.size)
        val inUse = attachmentsInUse(ids)
        // A file is in the folder of the current storage mode, or still in the other one.
        val imageRoots = listOfNotNull(getCurrentImagesDirectory(), getAlternateImagesDirectory())
        val audioRoots = listOfNotNull(getCurrentAudioDirectory(), getAlternateAudioDirectory())
        val fileRoots = listOfNotNull(getCurrentFilesDirectory(), getAlternateFilesDirectory())
        attachments.forEachIndexed { index, attachment ->
            val name =
                when (attachment) {
                    is Audio -> attachment.name
                    is FileAttachment -> attachment.localName
                }
            if (inUse == null || name in inUse) {
                (progress as? MutableStateFlow<Progress?>)?.value =
                    DeleteAttachmentProgress(index + 1, attachments.size)
                return@forEachIndexed
            }
            val roots =
                when (attachment) {
                    is Audio -> audioRoots
                    is FileAttachment -> if (attachment.isImage) imageRoots else fileRoots
                }
            roots.forEach { root -> File(root, name).delete() }
            (progress as? MutableStateFlow<Progress?>)?.value =
                DeleteAttachmentProgress(index + 1, attachments.size)
        }
    }
    if (ids?.isNotEmpty() == true) {
        WidgetProvider.sendBroadcast(this, ids)
    }
    (progress as? MutableStateFlow<Progress?>)?.value = DeleteAttachmentProgress(inProgress = false)
}

/**
 * Names of the attachment files that notes other than [excluded] use, in one query. Null if the
 * database cannot tell: then no file may be deleted.
 */
private fun ContextWrapper.attachmentsInUse(excluded: LongArray?): Set<String>? =
    try {
        val database = NotallyDatabase.getDatabase(this).value
        val skip = excluded?.toHashSet() ?: emptySet()
        // Raw query: Room does not allow its queries on the main thread, some callers run there.
        database
            ?.openHelper
            ?.readableDatabase
            ?.query("SELECT id, images, files, audios FROM BaseNote")
            ?.use { c ->
                val names = HashSet<String>()
                while (c.moveToNext()) {
                    if (c.getLong(0) in skip) continue
                    Converters.jsonToFiles(c.getString(1)).mapTo(names) { it.localName }
                    Converters.jsonToFiles(c.getString(2)).mapTo(names) { it.localName }
                    Converters.jsonToAudios(c.getString(3)).mapTo(names) { it.name }
                }
                names
            }
    } catch (e: Exception) {
        Log.w(TAG, "Cannot check which attachments are in use: ${e.javaClass.simpleName}")
        null
    }

fun Context.getBackupDir() = getEmptyFolder("backup")

fun Context.getExportedPath() = getEmptyFolder("exported")

fun ContextWrapper.getLogsDir() =
    try {
        getExternalMediaDirectory("logs")
    } catch (_: Exception) {
        File(filesDir, "logs").also { it.mkdir() }
    }

const val APP_LOG_FILE_NAME = "notallyx-logs"

fun ContextWrapper.getLogFile(): File {
    return File(getLogsDir(), "$APP_LOG_FILE_NAME.txt")
}

fun ContextWrapper.getExternalMediaDirectory(name: String = ""): File {
    return getDirectory(
        requireNotNull(externalMediaDirs.firstOrNull()) {
            "External media directory does not exist"
        },
        name,
    )
}

fun ContextWrapper.keepOnlyNewest(parentDir: File, keepCount: Int) {
    if (!parentDir.exists() || !parentDir.isDirectory) return
    val folders = parentDir.listFiles()?.sortedByDescending { it.name } ?: return
    folders
        .drop(keepCount)
        .takeIf { it.isNotEmpty() }
        ?.let { foldersToDelete ->
            log(
                "IOExtensions",
                msg =
                    "Keeping only $keepCount latest in '${parentDir.name}', therefore deleting ${foldersToDelete.size} oldest: ${
                        foldersToDelete.joinToString("', '")
                    }",
            )
            foldersToDelete.forEach { it.deleteRecursively() }
        }
}

private fun getDirectory(dir: File, name: String): File {
    val file = File(dir, name)
    if (file.exists()) {
        if (!file.isDirectory) {
            file.delete()
            file.createDirectory()
        }
    } else file.createDirectory()
    return file
}

private fun File.createDirectory() {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
        try {
            Files.createDirectories(toPath())
        } catch (e: FileAlreadyExistsException) {
            if (!isDirectory)
                throw IOException(
                    "Creating directory '${toPath()}' did not work because a file with that name already exists and was not properly deleted",
                    e,
                )
        }
    } else mkdirs()
}

private fun Context.getEmptyFolder(name: String): File {
    val folder = File(cacheDir, name)
    if (folder.exists()) {
        folder.clearDirectory()
    } else folder.mkdir()
    return folder
}

fun String.mimeTypeToFileExtension(): String? {
    return when (this) {
        "image/png" -> "png"
        "image/jpeg" -> "jpg"
        "image/webp" -> "webp"
        else -> null
    }
}

fun String.getMimeType(): String? {
    return URLConnection.guessContentTypeFromName(this)
}

fun File.listFilesRecursive(filter: FileFilter? = null): List<File> {
    val files = mutableListOf<File>()
    files.addAll(walkTopDown().filter { filter?.accept(it) ?: true })
    return files
}

const val MIME_TYPE_ZIP = "application/zip"
const val MIME_TYPE_JSON = "application/json"

class ZipVerificationException(message: String, cause: Throwable? = null) :
    RuntimeException(message, cause)

fun ZipFile.verify(databaseFile: File) {
    if (!isValidZipFile) {
        throw ZipVerificationException("ZipFile '${file}' is not a valid ZIP!")
    }
    val dbEntry =
        fileHeaders.find { it.fileName == DATABASE_NAME }
            ?: throw ZipVerificationException("Database file missing in ZipFile '${file}'")
    if (isEncrypted) {
        verifyEncryptedArchive()
    } else {
        verifyCrc(databaseFile, dbEntry)
    }
}

private fun ZipFile.verifyCrc(databaseFile: File, dbEntry: FileHeader) {
    // Compare CRC
    val originalCrc = calculateCrc(File(databaseFile.path).inputStream()).value
    if (dbEntry.crc != originalCrc) {
        throw ZipVerificationException(
            "ZipFile '${file}' contains mismatched CRC for '${DATABASE_NAME}'!"
        )
    }

    // The CRC in the header comes from the source file: read every entry, also the database, to
    // check the bytes in the ZIP.
    for (fileHeader in fileHeaders) {
        // Directories have no CRC
        if (fileHeader.isDirectory) continue
        // Get expected CRC from ZIP metadata
        val expected = fileHeader.crc
        // Compute actual CRC
        val actual = calculateCrc(this.getInputStream(fileHeader)).value
        if (expected != actual) {
            throw ZipVerificationException(
                "ZipFile '${file}' contains mismatched CRC for '${fileHeader.fileName}'!"
            )
        }
    }
}

private fun calculateCrc(inputStream: InputStream): CRC32 =
    CRC32().apply {
        inputStream.use { input ->
            val buffer = ByteArray(1024 * 64)
            var read: Int
            while (input.read(buffer).also { read = it } != -1) {
                update(buffer, 0, read)
            }
        }
    }

private fun ZipFile.verifyEncryptedArchive() {
    for (fh in fileHeaders) {
        if (fh.isDirectory) continue
        try {
            getInputStream(fh).use { input ->
                val buffer = ByteArray(64 * 1024)
                while (true) {
                    val read = input.read(buffer)
                    if (read == -1) break // fully read → MAC verified
                }
            }
        } catch (e: Exception) {
            throw ZipVerificationException(
                "ZipFile '${file}' contains corrupt encrypted files!",
                e,
            ) // wrong password or corrupted entry
        }
    }
}

fun Context.md5Hash(uri: Uri): ByteArray? {
    return contentResolver.openInputStream(uri)?.md5Hash()
}

fun File.md5Hash(): ByteArray {
    return inputStream().md5Hash()
}

fun InputStream.md5Hash(): ByteArray {
    val digest = MessageDigest.getInstance("MD5")
    use { fis ->
        val buffer = ByteArray(BUFFER_SIZE / 2)
        var bytes = fis.read(buffer)
        while (bytes != -1) {
            digest.update(buffer, 0, bytes)
            bytes = fis.read(buffer)
        }
    }
    return digest.digest()
}
