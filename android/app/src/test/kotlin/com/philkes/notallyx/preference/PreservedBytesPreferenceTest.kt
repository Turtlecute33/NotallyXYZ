package com.philkes.notallyx.preference

import android.content.Context
import android.content.SharedPreferences
import androidx.test.core.app.ApplicationProvider
import com.philkes.notallyx.presentation.viewmodel.preference.ByteArrayPreference
import com.philkes.notallyx.presentation.viewmodel.preference.EncryptedPassphrasePreference
import java.io.File
import kotlin.random.Random
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/**
 * The database IV and the encrypted passphrase are kept as ISO-8859-1 strings in the XML
 * preferences. These tests write them with the real SharedPreferences code, read the XML file again
 * in a new SharedPreferences object and compare every byte.
 */
@RunWith(RobolectricTestRunner::class)
@Config(manifest = Config.NONE, sdk = [35])
class PreservedBytesPreferenceTest {

    private val context = ApplicationProvider.getApplicationContext<Context>()

    private fun file(name: String) = File(context.dataDir, "shared_prefs/$name.xml")

    /** A new SharedPreferences object that reads [file] from disk, not the cached one. */
    private fun reload(file: File): SharedPreferences {
        val constructor =
            Class.forName("android.app.SharedPreferencesImpl")
                .getDeclaredConstructor(File::class.java, Int::class.javaPrimitiveType)
        constructor.isAccessible = true
        return constructor.newInstance(file, Context.MODE_PRIVATE) as SharedPreferences
    }

    @Test
    fun `an IV and a passphrase that end with a line break are the same after a reload`() {
        val name = "line_break"
        val preferences = context.getSharedPreferences(name, Context.MODE_PRIVATE)
        val iv = ByteArray(16) { (it + 1).toByte() }.apply { this[15] = '\n'.code.toByte() }
        val passphrase = ByteArray(80) { (it + 1).toByte() }.apply { this[79] = '\n'.code.toByte() }

        ByteArrayPreference("encryption_iv", preferences, null).save(iv)
        EncryptedPassphrasePreference("database_encryption_key", preferences, ByteArray(0))
            .save(passphrase)

        // The XML writer puts the indent of the end tag after the escaped line break.
        assertTrue(file(name).readText().contains("&#10;    </string>"))
        val reloaded = reload(file(name))
        assertArrayEquals(iv, ByteArrayPreference("encryption_iv", reloaded, null).value)
        assertArrayEquals(
            passphrase,
            EncryptedPassphrasePreference("database_encryption_key", reloaded, ByteArray(0)).value,
        )
    }

    @Test
    fun `every byte value is the same after a reload from the XML file`() {
        val name = "preserved_bytes"
        val preferences = context.getSharedPreferences(name, Context.MODE_PRIVATE)
        val allBytes = ByteArray(256) { it.toByte() }
        // The values of the app: a 16 byte IV and an 80 byte encrypted passphrase, many times.
        val random = Random(42)
        val ivs = List(200) { random.nextBytes(16) }
        val passphrases = List(200) { random.nextBytes(80) }

        ByteArrayPreference("all", preferences, null).save(allBytes)
        ivs.forEachIndexed { index, bytes ->
            ByteArrayPreference("iv$index", preferences, null).save(bytes)
        }
        passphrases.forEachIndexed { index, bytes ->
            EncryptedPassphrasePreference("key$index", preferences, ByteArray(0)).save(bytes)
        }

        // Control characters are escaped, for example carriage return as "&#13;".
        val xml = file(name).readText()
        assertTrue(xml.contains("&#13;"))
        assertTrue(xml.contains("&#0;"))

        val reloaded = reload(file(name))
        assertArrayEquals(allBytes, ByteArrayPreference("all", reloaded, null).value)
        ivs.forEachIndexed { index, bytes ->
            assertArrayEquals(bytes, ByteArrayPreference("iv$index", reloaded, null).value)
        }
        passphrases.forEachIndexed { index, bytes ->
            assertArrayEquals(
                bytes,
                EncryptedPassphrasePreference("key$index", reloaded, ByteArray(0)).value,
            )
        }
    }
}
