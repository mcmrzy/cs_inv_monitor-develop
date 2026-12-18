package com.csergy.app1

import android.os.Build
import io.flutter.plugin.common.BinaryMessenger
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel
import java.io.File
import java.util.concurrent.Executors

internal class AppUpdateChannel(private val activity: MainActivity, messenger: BinaryMessenger) {
    private val executor = Executors.newSingleThreadExecutor()
    private val context = activity.applicationContext
    private val channel = MethodChannel(messenger, "csergy/app_updates")

    init {
        channel.setMethodCallHandler(::handle)
    }

    fun close() {
        channel.setMethodCallHandler(null)
        executor.shutdownNow()
    }

    private fun handle(call: MethodCall, result: MethodChannel.Result) {
        executor.execute {
            fun success(value: Any?) = context.mainExecutor.execute { result.success(value) }
            try {
                val prefs = AppUpdateJob.prefs(context)
                val supportsSilent = Build.VERSION.SDK_INT >= Build.VERSION_CODES.S
                when (call.method) {
                    "preferences" -> success(mapOf(
                        "auto_download" to AppUpdateJob.autoDownloadEnabled(prefs),
                        "auto_install" to AppUpdateJob.autoInstallRequested(prefs),
                        "supports_silent" to supportsSilent,
                    ))
                    "initialize", "configure" -> {
                        val explicit = call.method == "configure"
                        val enabled = if (explicit) call.argument<Boolean>("auto_download") == true
                            else AppUpdateJob.autoDownloadEnabled(prefs)
                        val hosts = call.argument<List<String>>("hosts").orEmpty().toSet()
                        val url = call.argument<String>("check_url").orEmpty()
                        if (enabled) AppUpdateFiles.openHTTPS(url, hosts).disconnect()
                        if (explicit || prefs.getString("check_url", null) != url || prefs.getStringSet("hosts", null) != hosts) {
                            val edit = prefs.edit().putString("check_url", url).putStringSet("hosts", hosts)
                            if (explicit) {
                                edit.putBoolean("auto_download", enabled)
                                edit.putBoolean("auto_install", call.argument<Boolean>("auto_install") == true)
                            }
                            check(edit.commit())
                        }
                        AppUpdateJob.configure(context, enabled)
                        success(null)
                    }
                    "baseMatches" -> {
                        val expected = call.argument<String>("base_sha256").orEmpty()
                        val file = AppUpdateFiles.installedAPK(context)
                        val installed = context.packageManager.getPackageInfo(context.packageName, 0).longVersionCode
                        success(file != null && installed == number(call, "base_version") &&
                            AppUpdateFiles.validHash(expected) && AppUpdateFiles.digest(file) == expected)
                    }
                    "applyDelta" -> {
                        val base = checkNotNull(AppUpdateFiles.installedAPK(context))
                        val patch = cacheFile(call, "patch_path")
                        check(AppUpdateFiles.digest(base) == call.argument<String>("base_sha256"))
                        check(patch.length() == number(call, "patch_size") &&
                            AppUpdateFiles.digest(patch) == call.argument<String>("patch_sha256"))
                        AppUpdateFiles.applyDelta(base, patch, cacheFile(call, "target_path"), number(call, "target_size"))
                        success(null)
                    }
                    "preparedPath" -> {
                        val hash = call.argument<String>("file_sha256").orEmpty()
                        val file = AppUpdateFiles.preparedFile(context, number(call, "version"), hash)
                        success(file.takeIf {
                            it.isFile && it.length() == number(call, "file_size") && AppUpdateFiles.digest(it) == hash
                        }?.path)
                    }
                    "tryInstall" -> {
                        val canCommit = {
                            supportsSilent && activity.isUpdateForeground && AppUpdateJob.autoDownloadEnabled(prefs) &&
                                AppUpdateJob.autoInstallRequested(prefs)
                        }
                        if (!canCommit()) {
                            success("confirmation_required")
                            return@execute
                        }
                        AppUpdateInstaller.install(context, cacheFile(call, "file_path"), number(call, "version"),
                            call.argument<String>("file_sha256").orEmpty(),
                            canCommit = canCommit,
                            callback = { success(it) })
                    }
                    else -> context.mainExecutor.execute { result.notImplemented() }
                }
            } catch (_: Exception) {
                context.mainExecutor.execute { result.error("APP_UPDATE", "Android update operation failed", null) }
            }
        }
    }

    private fun number(call: MethodCall, name: String) = checkNotNull(call.argument<Number>(name)).toLong()

    private fun cacheFile(call: MethodCall, name: String): File {
        val path = File(checkNotNull(call.argument<String>(name))).canonicalFile
        require(path.path.startsWith(context.cacheDir.canonicalPath + File.separator))
        return path
    }
}
