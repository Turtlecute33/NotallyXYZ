package com.philkes.notallyx.utils.security

import androidx.biometric.BiometricPrompt
import org.junit.Assert.assertEquals
import org.junit.Test

class AuthenticationCallbackTest {

    @Test
    fun `a finger that is not recognized does not end the authentication`() {
        val failures = mutableListOf<Int?>()
        val callback = authenticationCallback(onSuccess = {}, onFailure = { failures.add(it) })

        callback.onAuthenticationFailed()
        assertEquals(emptyList<Int?>(), failures)

        callback.onAuthenticationError(BiometricPrompt.ERROR_USER_CANCELED, "Cancel")
        assertEquals(listOf<Int?>(BiometricPrompt.ERROR_USER_CANCELED), failures)
    }
}
