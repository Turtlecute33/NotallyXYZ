package android.print

import android.content.ContentResolver
import android.content.Context
import android.os.Handler
import android.os.Looper
import android.util.Log
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.documentfile.provider.DocumentFile
import com.philkes.notallyx.utils.nameWithoutExtension

private const val TAG = "PdfExtensions"

/**
 * Needs to be in android.print package to access the package private methods of
 * [PrintDocumentAdapter]
 */
fun Context.printPdf(file: DocumentFile, content: String, pdfPrintListener: PdfPrintListener) {
    val webView = WebView(this)
    // The page is built from note content: it must not load anything from the network or files.
    webView.settings.blockNetworkLoads = true
    webView.settings.blockNetworkImage = true
    webView.settings.allowFileAccess = false
    webView.settings.allowContentAccess = false
    // The WebView is not shown: free it when the PDF is written or the print failed. Later, not
    // inside the callback of the WebView itself.
    val destroy = { Handler(Looper.getMainLooper()).post { webView.destroy() } }
    val listener =
        object : PdfPrintListener {
            override fun onSuccess(file: DocumentFile) {
                destroy()
                pdfPrintListener.onSuccess(file)
            }

            override fun onFailure(message: CharSequence?) {
                destroy()
                pdfPrintListener.onFailure(message)
            }
        }
    webView.loadDataWithBaseURL(null, content, "text/html", "utf-8", null)
    webView.webViewClient =
        object : WebViewClient() {

            override fun onPageFinished(view: WebView?, url: String?) {
                val adapter = webView.createPrintDocumentAdapter(file.nameWithoutExtension!!)
                contentResolver.printPdf(file, adapter, listener)
            }

            @Suppress("DEPRECATION")
            override fun onReceivedError(
                view: WebView?,
                errorCode: Int,
                description: String?,
                failingUrl: String?,
            ) {
                Log.w(TAG, "PDF WebView load error $errorCode: $description @ $failingUrl")
            }
        }
}

private fun ContentResolver.printPdf(
    file: DocumentFile,
    adapter: PrintDocumentAdapter,
    pdfPrintListener: PdfPrintListener,
) {
    val onLayoutResult =
        object : PrintDocumentAdapter.LayoutResultCallback() {

            override fun onLayoutFailed(error: CharSequence?) {
                pdfPrintListener.onFailure(error)
            }

            override fun onLayoutFinished(info: PrintDocumentInfo?, changed: Boolean) {
                this@printPdf.writeToFile(file, adapter, pdfPrintListener)
            }
        }

    adapter.onLayout(null, createPrintAttributes(), null, onLayoutResult, null)
}

private fun ContentResolver.writeToFile(
    file: DocumentFile,
    adapter: PrintDocumentAdapter,
    pdfPrintListener: PdfPrintListener,
) {
    // "t": a file that is already there is emptied first, so no old bytes stay at its end.
    val fileDescriptor = openFileDescriptor(file.uri, "rwt")
    val onWriteResult =
        object : PrintDocumentAdapter.WriteResultCallback() {

            override fun onWriteFailed(error: CharSequence?) {
                fileDescriptor?.close()
                pdfPrintListener.onFailure(error)
            }

            override fun onWriteCancelled() {
                fileDescriptor?.close()
                pdfPrintListener.onFailure(null)
            }

            override fun onWriteFinished(pages: Array<out PageRange>?) {
                fileDescriptor?.close()
                pdfPrintListener.onSuccess(file)
            }
        }

    val pages = arrayOf(PageRange.ALL_PAGES)
    adapter.onWrite(pages, fileDescriptor, null, onWriteResult)
}

private fun createPrintAttributes(): PrintAttributes {
    return with(PrintAttributes.Builder()) {
        setMediaSize(PrintAttributes.MediaSize.ISO_A4)
        setMinMargins(PrintAttributes.Margins.NO_MARGINS)
        setResolution(PrintAttributes.Resolution("Standard", "Standard", 100, 100))
        build()
    }
}

interface PdfPrintListener {

    fun onSuccess(file: DocumentFile)

    fun onFailure(message: CharSequence?)
}
