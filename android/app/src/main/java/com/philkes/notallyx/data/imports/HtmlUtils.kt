package com.philkes.notallyx.data.imports

import androidx.core.util.PatternsCompat
import com.philkes.notallyx.data.model.SpanRepresentation
import org.jsoup.Jsoup
import org.jsoup.nodes.Document
import org.jsoup.nodes.Element
import org.jsoup.nodes.TextNode

/**
 * Tries to parse the plain body text from the text as well as parse all text formatting into
 * [SpanRepresentation]s
 */
fun parseBodyAndSpansFromHtml(
    html: String,
    rootTag: String = "body",
    useInnermostRootTag: Boolean = false,
    brTagsAsNewLine: Boolean = true,
    paragraphsAsNewLine: Boolean = false,
): Pair<String, MutableList<SpanRepresentation>> {
    val document: Document = Jsoup.parse(html)
    val rootNoteElement = document.body().getElementsByTag(rootTag)
    if (rootNoteElement.isEmpty()) {
        return Pair("", mutableListOf())
    }
    val rootElement =
        if (useInnermostRootTag) rootNoteElement.last()!! else rootNoteElement.first()!!
    val bodyText = StringBuilder()
    val spans = mutableListOf<SpanRepresentation>()
    processElement(
        rootElement,
        bodyText,
        spans,
        brTagsAsNewLine = brTagsAsNewLine,
        paragraphsAsNewLine = paragraphsAsNewLine,
    )
    val body = bodyText.trimEnd().toString()
    // A span in the white space at the end is removed, a span that ends in it ends with the text.
    val spansInBody =
        spans
            .filter { it.start < body.length }
            .map { if (it.end > body.length) it.copy(end = body.length) else it }
    return Pair(body, spansInBody.toMutableList())
}

/**
 * Adds plain text to [bodyText] and adds [SpanRepresentation]s:
 * - `<b>` or `font-weight`>`400` -> [SpanRepresentation.bold]
 * - `<i>` or `font-style:italic` -> [SpanRepresentation.italic]
 * - `<s>` -> [SpanRepresentation.strikethrough]
 * - `<a>` or text starting with `http` -> [SpanRepresentation.link]
 * - `<span>` with `font-family` includes `monospace` or `Source Code Pro` ->
 *   [SpanRepresentation.monospace]
 */
private fun processElement(
    element: Element,
    bodyText: StringBuilder,
    spans: MutableList<SpanRepresentation>,
    brTagsAsNewLine: Boolean,
    paragraphsAsNewLine: Boolean,
) {
    val nested = { e: Element ->
        processElement(e, bodyText, spans, brTagsAsNewLine, paragraphsAsNewLine)
    }
    for (child in element.childNodes()) {
        when (child) {
            is TextNode -> {
                // If the child is a text node, append its text and update the offset
                val text = child.text()
                if (text != " ") {
                    bodyText.appendWithUrlCheck(text, spans)
                }
            }

            is Element -> {
                when (child.tagName()) {
                    "b" -> {
                        handleTextSpan(child, bodyText, spans, nested, bold = true)
                    }

                    "i" -> {
                        handleTextSpan(child, bodyText, spans, nested, italic = true)
                    }

                    "s" -> {
                        handleTextSpan(child, bodyText, spans, nested, strikethrough = true)
                    }

                    "span" -> {
                        handleTextSpan(
                            child,
                            bodyText,
                            spans,
                            nested,
                            monospace = child.isMonospaceFont(),
                            bold = child.isBold(),
                            italic = child.isItalic(),
                        )
                    }

                    "a" -> {
                        handleTextSpan(
                            child,
                            bodyText,
                            spans,
                            nested,
                            link = true,
                            linkData = child.attr("href"),
                        )
                    }

                    "div" -> {
                        // div always means new-line, except for first
                        if (bodyText.isNotEmpty()) {
                            bodyText.append("\n")
                        }
                        processElement(
                            child,
                            bodyText,
                            spans,
                            brTagsAsNewLine = brTagsAsNewLine,
                            paragraphsAsNewLine = paragraphsAsNewLine,
                        )
                    }

                    "br" -> {
                        if (brTagsAsNewLine) {
                            bodyText.append("\n")
                        }
                    }

                    else -> {
                        processElement(child, bodyText, spans, brTagsAsNewLine, paragraphsAsNewLine)
                        if (
                            paragraphsAsNewLine &&
                                (child.tagName().startsWith("h") || child.tagName() == "p")
                        ) {
                            bodyText.append("\n")
                        }
                    }
                }
            }
        }
    }
}

private fun handleTextSpan(
    element: Element,
    bodyText: StringBuilder,
    spans: MutableList<SpanRepresentation>,
    processChildren: (Element) -> Unit,
    bold: Boolean = false,
    italic: Boolean = false,
    link: Boolean = false,
    linkData: String? = null,
    strikethrough: Boolean = false,
    monospace: Boolean = false,
) {
    val spanStart = bodyText.length
    if (element.children().isEmpty()) {
        val text = element.ownText()
        if (link) {
            bodyText.append(text)
        } else {
            bodyText.appendWithUrlCheck(text, spans)
        }
    } else {
        // Nested elements, e.g. <b>Hello <i>World</i></b>: keep their text and formatting.
        val firstNestedSpan = spans.size
        processChildren(element)
        if (link) {
            spans.subList(firstNestedSpan, spans.size).removeAll { it.link }
        }
    }
    if (bold || italic || link || strikethrough || monospace) {
        spans.add(
            SpanRepresentation(
                start = spanStart,
                end = bodyText.length,
                bold = bold,
                link = link,
                linkData = linkData,
                italic = italic,
                monospace = monospace,
                strikethrough = strikethrough,
            )
        )
    }
}

private fun StringBuilder.appendWithUrlCheck(text: String, spans: MutableList<SpanRepresentation>) {
    checkForUrlSpan(text, spans, length)
    append(text)
}

private fun checkForUrlSpan(
    text: String,
    spans: MutableList<SpanRepresentation>,
    elementOffset: Int,
) {
    val matcher = PatternsCompat.WEB_URL.matcher(text)
    while (matcher.find()) {
        val url = matcher.group()
        if (!url.startsWith("http")) continue
        spans.add(
            SpanRepresentation(
                start = elementOffset + matcher.start(),
                end = elementOffset + matcher.end(),
                link = true,
                linkData = url,
            )
        )
    }
}

private fun Element.isMonospaceFont(): Boolean {
    val fontFamily = attr("style")
    return fontFamily.contains("monospace", ignoreCase = true) ||
        fontFamily.contains("Source Code Pro", ignoreCase = true)
}

private val FONT_WEIGHT = Regex("font-weight\\s*:\\s*([^;!]*)", RegexOption.IGNORE_CASE)

private fun Element.isBold(): Boolean {
    val fontWeight = FONT_WEIGHT.find(attr("style"))?.groupValues?.get(1)?.trim()?.lowercase()
    return fontWeight == "bold" ||
        fontWeight == "bolder" ||
        (fontWeight?.toIntOrNull() ?: 0) > 400 // Google Keep normal text has fontWeight 400
}

private fun Element.isItalic(): Boolean {
    val style = attr("style")
    return style.contains("font-style:italic")
}
