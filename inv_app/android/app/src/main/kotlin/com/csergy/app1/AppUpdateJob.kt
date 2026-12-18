package com.csergy.app1

import android.app.job.JobInfo
import android.app.job.JobParameters
import android.app.job.JobScheduler
import android.app.job.JobService
import android.content.ComponentName
import android.content.Context
import android.content.SharedPreferences
import org.json.JSONObject
import java.util.concurrent.Executors
import java.util.concurrent.Future

class AppUpdateJob : JobService() {
    private val executor = Executors.newSingleThreadExecutor()
    private val work = mutableMapOf<Int, Pair<JobParameters, Future<*>>>()

    override fun onStartJob(params: JobParameters): Boolean {
        val network = params.network ?: return false
        val task = executor.submit {
            val retry = try {
                val settings = prefs(this)
                if (autoDownloadEnabled(settings)) {
                    val hosts = settings.getStringSet("hosts", emptySet()).orEmpty()
                    val installed = packageManager.getPackageInfo(packageName, 0).longVersionCode
                    val url = settings.getString("check_url", "").orEmpty()
                    val connection = AppUpdateFiles.openHTTPS(
                        "$url?platform=android&version_code=$installed&delta_format=csad1", hosts, network,
                    )
                    val data = try {
                        check(connection.responseCode == 200)
                        connection.inputStream.bufferedReader(Charsets.UTF_8).use { reader ->
                            val body = CharArray(16385)
                            var length = 0
                            while (length < body.size) {
                                val count = reader.read(body, length, body.size - length)
                                if (count < 0) break
                                length += count
                            }
                            check(length < body.size)
                            val response = JSONObject(String(body, 0, length))
                            check(response.optInt("code", -1) == 0)
                            response.getJSONObject("data")
                        }
                    } finally {
                        connection.disconnect()
                    }
                    // Anonymous background checks only prepare broadly published updates.
                    if (data.optBoolean("background_eligible")) {
                        AppUpdateFiles.Release.parse(data, installed)?.let {
                            AppUpdateFiles.prepare(this, network, it, hosts)
                        }
                    }
                }
                false
            } catch (_: Exception) {
                true
            }
            mainExecutor.execute {
                if (work[params.jobId]?.first === params) {
                    work.remove(params.jobId)
                    jobFinished(params, retry)
                }
            }
        }
        work.put(params.jobId, params to task)?.second?.cancel(true)
        return true
    }

    override fun onStopJob(params: JobParameters): Boolean {
        if (work[params.jobId]?.first === params) {
            work.remove(params.jobId)?.second?.cancel(true)
        }
        return true
    }

    override fun onDestroy() {
        work.clear()
        executor.shutdownNow()
        super.onDestroy()
    }

    companion object {
        private const val PERIODIC_JOB = 19051
        private const val INITIAL_JOB = 19052

        internal fun prefs(context: Context) = context.getSharedPreferences("app_updates", Context.MODE_PRIVATE)

        internal fun autoDownloadEnabled(prefs: SharedPreferences) = prefs.getBoolean("auto_download", true)

        internal fun autoInstallRequested(prefs: SharedPreferences) = prefs.getBoolean("auto_install", true)

        internal fun configure(context: Context, enabled: Boolean) {
            val scheduler = context.getSystemService(JobScheduler::class.java)
            if (!enabled) {
                scheduler.cancel(PERIODIC_JOB)
                scheduler.cancel(INITIAL_JOB)
                return
            }
            if (scheduler.getPendingJob(PERIODIC_JOB) != null) return
            val service = ComponentName(context, AppUpdateJob::class.java)
            val period = 12L * 60 * 60 * 1000
            val periodic = JobInfo.Builder(PERIODIC_JOB, service)
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_UNMETERED)
                .setRequiresBatteryNotLow(true)
                .setRequiresStorageNotLow(true)
                .setPeriodic(period)
                .setPersisted(true)
                .build()
            val initial = JobInfo.Builder(INITIAL_JOB, service)
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_UNMETERED)
                .setRequiresBatteryNotLow(true)
                .setRequiresStorageNotLow(true)
                .build()
            check(scheduler.schedule(periodic) == JobScheduler.RESULT_SUCCESS)
            try {
                check(scheduler.schedule(initial) == JobScheduler.RESULT_SUCCESS)
            } catch (error: Exception) {
                scheduler.cancel(PERIODIC_JOB)
                throw error
            }
        }
    }
}
