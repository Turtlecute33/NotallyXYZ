package com.philkes.notallyx.data.imports.txt

import com.philkes.notallyx.data.model.ListItem

fun CharSequence.extractListItems(regex: Regex): List<ListItem> {
    return regex
        .findAll(this)
        .mapIndexedNotNull { idx, matchResult ->
            val isChild = matchResult.groupValues[1] != ""
            val isChecked = matchResult.groupValues[2] != ""
            val itemText = matchResult.groupValues[3]
            if (itemText.isNotBlank()) {
                ListItem(itemText.trimStart(), isChecked, isChild, idx, mutableListOf())
            } else null
        }
        .toList()
}

fun CharSequence.findListSyntaxRegex(
    checkContains: Boolean = false,
    plainNewLineAllowed: Boolean = false,
): Regex? {
    val checkCallback: (String) -> Boolean =
        if (checkContains) {
            { string -> startsWith(string) || contains(string, ignoreCase = true) }
        } else {
            { string -> startsWith(string) }
        }
    // The indent is spaces and tabs only: a blank line or "\r\n" must not make the next item a
    // child.
    if (checkCallback("- [ ]") || checkCallback("- [x]")) {
        return "\n?([ \\t]*)-? ?\\[? ?([xX]?)\\]?(.*)".toRegex()
    }
    if (checkCallback("[ ]") || checkCallback("[✓]")) {
        return "\n?([ \\t]*)\\[? ?(✓?)\\]?(.*)".toRegex()
    }
    if (checkCallback("-") || checkCallback("*")) {
        return "\n?([ \\t]*)[-*]?[ \\t]*()(.*)".toRegex()
    }
    if (plainNewLineAllowed && contains("\n")) {
        return "\n?([ \\t]*)()(.*)".toRegex()
    }
    return null
}
