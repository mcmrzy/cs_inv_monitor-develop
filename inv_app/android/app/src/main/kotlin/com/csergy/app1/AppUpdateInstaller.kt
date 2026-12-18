package com.csergy.app1

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import android.content.pm.PackageManager
import android.os.Build
import android.os.Handler
import android.os.Looper
import java.io.File
import java.util.concurrent.ConcurrentHashMap

class AppUpdateInstallReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val id = intent.getIntExtra("csergy_session", -1)
        val installer = context.packageManager.packageInstaller
        val status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE)
        if (status == PackageInstaller.STATUS_PENDING_USER_ACTION) {
            runCatching { installer.abandonSession(id) }
        }
        AppUpdateInstaller.finish(id, when (status) {
            PackageInstaller.STATUS_SUCCESS -> "installed"
            PackageInstaller.STATUS_PENDING_USER_ACTION -> "confirmation_required"
            else -> "failed"
        })
    }
}

internal object AppUpdateInstaller {
    private val callbacks = ConcurrentHashMap<Int, (String) -> Unit>()

    fun finish(id: Int, result: String) {
        callbacks.remove(id)?.invoke(result)
    }

    @Suppress("DEPRECATION")
    fun install(context: Context, apk: File, version: Long, hash: String,
                canCommit: () -> Boolean, callback: (String) -> Unit) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S || !context.packageManager.canRequestPackageInstalls()) {
            callback("confirmation_required")
            return
        }
        val pm = context.packageManager
        val flags = PackageManager.GET_SIGNING_CERTIFICATES
        val current = pm.getPackageInfo(context.packageName, flags)
        val candidate = pm.getPackageArchiveInfo(apk.path, flags)
        val currentCerts = current.signingInfo?.apkContentsSigners?.toSet().orEmpty()
        if (candidate == null || candidate.packageName != context.packageName || candidate.longVersionCode != version ||
            version <= current.longVersionCode || currentCerts.isEmpty() ||
            currentCerts != candidate.signingInfo?.apkContentsSigners?.toSet() ||
            apk.length() !in 1..AppUpdateFiles.MAX_APK || AppUpdateFiles.digest(apk) != hash) {
            callback("failed")
            return
        }
        val installer = pm.packageInstaller
        val parameters = PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL)
            .apply {
                setAppPackageName(context.packageName)
                setSize(apk.length())
                setRequireUserAction(PackageInstaller.SessionParams.USER_ACTION_NOT_REQUIRED)
            }
        val id = installer.createSession(parameters)
        try {
            installer.openSession(id).use { session ->
                apk.inputStream().buffered().use { input ->
                    session.openWrite("base.apk", 0, apk.length()).use { output ->
                        AppUpdateFiles.transfer(input, output, apk.length())
                        session.fsync(output)
                    }
                }
                // Activity state can change while we are hashing or staging.
                if (!canCommit()) {
                    installer.abandonSession(id)
                    callback("confirmation_required")
                    return
                }
                callbacks[id] = callback
                val intent = Intent(context, AppUpdateInstallReceiver::class.java)
                    .putExtra("csergy_session", id)
                val pending = PendingIntent.getBroadcast(context, id, intent,
                    PendingIntent.FLAG_MUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
                session.commit(pending.intentSender)
            }
            Handler(Looper.getMainLooper()).postDelayed({
                if (callbacks.containsKey(id)) {
                    runCatching { installer.abandonSession(id) }
                    finish(id, "failed")
                }
            }, 90_000)
        } catch (error: Exception) {
            callbacks.remove(id)
            runCatching { installer.abandonSession(id) }
            throw error
        }
    }
}
