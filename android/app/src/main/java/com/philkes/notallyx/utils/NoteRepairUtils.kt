package com.philkes.notallyx.utils

import androidx.room.withTransaction
import androidx.sqlite.db.SupportSQLiteDatabase
import com.philkes.notallyx.data.NotallyDatabase
import com.philkes.notallyx.data.dao.BaseNoteDao
import com.philkes.notallyx.data.dao.BaseNoteDao.Companion.MAX_BODY_CHAR_LENGTH
import com.philkes.notallyx.data.model.BaseNote
import com.philkes.notallyx.data.model.Converters
import com.philkes.notallyx.data.model.ListItem
import com.philkes.notallyx.data.model.Type
import com.philkes.notallyx.utils.NoteSplitUtils.splitOversizedExistingNoteForMigration
import com.philkes.notallyx.utils.NoteSplitUtils.withoutAttachmentsAndAlerts

/**
 * Utilities to repair oversized note rows that can cause SQLiteBlobTooBigException during reads.
 */
object NoteRepairUtils {

    /** Characters per read: at most 4 bytes each, so a part fits in the cursor window (2 MB). */
    private const val READ_PART_LENGTH = 200_000

    /**
     * A note row that is larger than the cursor window cannot be read at once. This reads its text,
     * spans and items in parts and writes the note back as notes that fit: a long text as text
     * notes with links to the next part, many list items as lists with the same title. Nothing is
     * deleted.
     */
    suspend fun splitOversizedRow(db: NotallyDatabase, id: Long) {
        db.withTransaction {
            val sqlite = db.openHelper.writableDatabase
            val body = sqlite.readInParts(id, "body")
            val spans = sqlite.readInParts(id, "spans")
            val items = sqlite.readInParts(id, "items")
            // Empty, the rest of the row can be read. The transaction undoes this on an error.
            sqlite.execSQL(
                "UPDATE BaseNote SET body = '', spans = '[]', items = '[]' WHERE id = ?",
                arrayOf<Any>(id),
            )
            val dao = db.getBaseNoteDao()
            val note =
                requireNotNull(dao.get(id)) { "Note (id: $id) does not exist" }
                    .copy(
                        body = body,
                        spans = Converters.jsonToSpans(spans.ifEmpty { "[]" }),
                        items = Converters.jsonToItems(items.ifEmpty { "[]" }),
                    )
            if (note.type == Type.NOTE && note.body.length > MAX_BODY_CHAR_LENGTH) {
                splitOversizedExistingNoteForMigration(note, dao)
            } else {
                insertListInParts(note, dao)
            }
        }
    }

    /** Reads [column] of the note [id] in parts. SQLite counts characters, as SUBSTR does. */
    private fun SupportSQLiteDatabase.readInParts(id: Long, column: String): String {
        val length =
            query("SELECT LENGTH($column) FROM BaseNote WHERE id = ?", arrayOf<Any>(id)).use {
                if (it.moveToFirst()) it.getInt(0) else 0
            }
        return buildString {
            for (start in 1..length step READ_PART_LENGTH) {
                query(
                        "SELECT SUBSTR($column, ?, ?) FROM BaseNote WHERE id = ?",
                        arrayOf<Any>(start, READ_PART_LENGTH, id),
                    )
                    .use { if (it.moveToFirst()) append(it.getString(0)) }
            }
        }
    }

    /**
     * The first part stays in the note, the next parts are new lists with the same title. A part
     * ends before an item that is not a child, so children stay with their parent. A text note has
     * no items: it is written back as it is.
     */
    private suspend fun insertListInParts(note: BaseNote, dao: BaseNoteDao) {
        val parts = ArrayList<List<ListItem>>()
        var part = ArrayList<ListItem>()
        var partLength = 0
        note.items.forEach { item ->
            val length = Converters.itemsToJSONArray(listOf(item)).toString().length
            if (part.isNotEmpty() && !item.isChild && partLength + length > MAX_BODY_CHAR_LENGTH) {
                parts.add(part)
                part = ArrayList()
                partLength = 0
            }
            part.add(item)
            partLength += length
        }
        parts.add(part)
        dao.insert(note.copy(items = parts.first()))
        parts.drop(1).forEachIndexed { index, items ->
            dao.insert(
                note
                    .withoutAttachmentsAndAlerts()
                    .copy(id = 0, title = "${note.title} (${index + 1})", items = items)
            )
        }
    }
}
