package com.philkes.notallyx.utils

import org.junit.Assert.assertTrue
import org.junit.Test

class MiscExtensionsTest {

    @Test
    fun `uniqueCurrentMillis grows with each call and does not wait`() {
        val start = System.nanoTime()
        val values = List(1000) { uniqueCurrentMillis() }
        val millis = (System.nanoTime() - start) / 1_000_000

        assertTrue(values.zipWithNext().all { (a, b) -> b > a })
        // With a sleep of 1 ms per call this took at least one second.
        assertTrue("took $millis ms", millis < 500)
    }
}
