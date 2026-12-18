package com.csergy.app1

import android.content.SharedPreferences
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.lang.reflect.Proxy

class AppUpdatePreferencesTest {
    @Test fun defaultsToDownloadingAndInstalling() {
        val prefs = preferences()
        assertTrue(AppUpdateJob.autoDownloadEnabled(prefs))
        assertTrue(AppUpdateJob.autoInstallRequested(prefs))
    }

    @Test fun preservesExplicitOptOuts() {
        val downloadOff = preferences("auto_download" to false)
        assertFalse(AppUpdateJob.autoDownloadEnabled(downloadOff))
        assertTrue(AppUpdateJob.autoInstallRequested(downloadOff))

        val installOff = preferences("auto_install" to false)
        assertTrue(AppUpdateJob.autoDownloadEnabled(installOff))
        assertFalse(AppUpdateJob.autoInstallRequested(installOff))
    }

    private fun preferences(vararg values: Pair<String, Boolean>): SharedPreferences {
        val saved = values.toMap()
        val type = SharedPreferences::class.java
        return Proxy.newProxyInstance(type.classLoader, arrayOf(type)) { _, method, args ->
            check(method.name == "getBoolean")
            saved[args[0] as String] ?: args[1]
        } as SharedPreferences
    }
}
