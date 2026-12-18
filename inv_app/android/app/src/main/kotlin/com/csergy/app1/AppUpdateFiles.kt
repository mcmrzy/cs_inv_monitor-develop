package com.csergy.app1

import android.content.Context
import android.net.Network
import org.json.JSONObject
import java.io.DataInputStream
import java.io.File
import java.io.InputStream
import java.io.OutputStream
import java.io.RandomAccessFile
import java.net.URL
import java.security.MessageDigest
import javax.net.ssl.HttpsURLConnection

internal object AppUpdateFiles {
    const val MAX_APK = 200L * 1024 * 1024
    private const val MAX_DELTA = 64L * 1024 * 1024
    private val hashPattern = Regex("[a-f0-9]{64}")
    private val magic = "CSAD1\n".toByteArray(Charsets.US_ASCII)

    data class Delta(val baseVersion: Long, val baseHash: String, val url: String,
                     val hash: String, val size: Long)

    data class Release(val version: Long, val url: String, val hash: String, val size: Long,
                       val delta: Delta?) {
        companion object {
            fun parse(json: JSONObject, installedVersion: Long): Release? {
                val version = json.optLong("latest_version_code")
                val hash = json.optString("file_sha256").lowercase()
                val size = json.optLong("file_size")
                if (!json.optBoolean("has_update") || version <= installedVersion ||
                    size !in 1..MAX_APK || !validHash(hash)) return null
                val delta = json.optJSONObject("delta")?.let {
                    val bytes = it.optLong("file_size")
                    val base = it.optString("base_sha256").lowercase()
                    val patch = it.optString("file_sha256").lowercase()
                    if (it.optLong("base_version_code") == installedVersion &&
                        it.optString("target_sha256").equals(hash, ignoreCase = true) &&
                        bytes in 1..MAX_DELTA && bytes < size && validHash(base) && validHash(patch)) {
                        Delta(installedVersion, base, it.optString("download_url"), patch, bytes)
                    } else null
                }
                return Release(version, json.optString("download_url"), hash, size, delta)
            }
        }
    }

    fun validHash(hash: String) = hashPattern.matches(hash)

    fun digest(file: File): String = file.inputStream().buffered().use { input ->
        val hash = MessageDigest.getInstance("SHA-256")
        val buffer = ByteArray(65536)
        while (true) {
            check(!Thread.currentThread().isInterrupted)
            val count = input.read(buffer)
            if (count < 0) break
            hash.update(buffer, 0, count)
        }
        hash.digest().joinToString("") { "%02x".format(it.toInt() and 0xff) }
    }

    fun installedAPK(context: Context): File? {
        val info = context.applicationInfo
        if (!info.splitSourceDirs.isNullOrEmpty()) return null
        return File(info.sourceDir).takeIf { it.isFile && it.length() in 1..MAX_DELTA }
    }

    fun directory(context: Context): File = File(context.cacheDir, "app-updates").apply { mkdirs() }

    fun preparedFile(context: Context, version: Long, hash: String): File {
        require(version > 0 && validHash(hash))
        return File(directory(context), "$version-$hash.apk")
    }

    fun openHTTPS(address: String, hosts: Set<String>, network: Network? = null): HttpsURLConnection {
        val url = URL(address)
        require(url.protocol == "https" && url.userInfo == null && url.host.lowercase() in hosts &&
            (url.port == -1 || url.port == 443))
        val connection = (network?.openConnection(url) ?: url.openConnection()) as HttpsURLConnection
        connection.instanceFollowRedirects = false
        connection.connectTimeout = 15_000
        connection.readTimeout = 30_000
        return connection
    }

    private fun download(network: Network, url: String, hosts: Set<String>, file: File, size: Long, hash: String) {
        val connection = openHTTPS(url, hosts, network)
        try {
            check(connection.responseCode == 200)
            connection.inputStream.buffered().use { input ->
                file.outputStream().buffered().use { output -> transfer(input, output, size) }
            }
            check(file.length() == size && digest(file) == hash)
        } finally {
            connection.disconnect()
        }
    }

    fun prepare(context: Context, network: Network, release: Release, hosts: Set<String>) {
        val dir = directory(context)
        val target = preparedFile(context, release.version, release.hash)
        if (target.length() == release.size && digest(target) == release.hash) return
        val candidate = File.createTempFile("download-", ".tmp", dir)
        try {
            val delta = release.delta
            val base = if (delta != null) installedAPK(context) else null
            var patched = false
            if (delta != null && base != null && digest(base) == delta.baseHash) {
                val patch = File.createTempFile("patch-", ".tmp", dir)
                try {
                    download(network, delta.url, hosts, patch, delta.size, delta.hash)
                    applyDelta(base, patch, candidate, release.size)
                    patched = digest(candidate) == release.hash
                } catch (_: Exception) {
                    check(!Thread.currentThread().isInterrupted)
                } finally {
                    patch.delete()
                }
            }
            if (!patched) download(network, release.url, hosts, candidate, release.size, release.hash)
            check(!Thread.currentThread().isInterrupted && candidate.renameTo(target))
            dir.listFiles()?.filter { it.extension == "apk" && it != target }?.forEach { it.delete() }
        } finally {
            candidate.delete()
        }
    }

    fun applyDelta(base: File, patch: File, output: File, targetSize: Long) {
        require(targetSize in 1..MAX_DELTA && patch.length() in 1..MAX_DELTA)
        DataInputStream(patch.inputStream().buffered()).use { input ->
            val header = ByteArray(magic.size)
            input.readFully(header)
            check(header.contentEquals(magic))
            RandomAccessFile(base, "r").use { original ->
                output.outputStream().buffered().use { result ->
                    val buffer = ByteArray(65536)
                    var remaining = targetSize
                    while (true) {
                        val opcode = input.readUnsignedByte()
                        if (opcode == 255) {
                            check(remaining == 0L && input.read() < 0)
                            break
                        }
                        val length = input.readInt()
                        check(length > 0 && length <= remaining)
                        if (opcode == 1) {
                            val offset = input.readInt().toLong()
                            check(offset >= 0 && offset + length <= original.length())
                            original.seek(offset)
                        } else check(opcode == 0)
                        var left = length
                        while (left > 0) {
                            check(!Thread.currentThread().isInterrupted)
                            val count = minOf(left, buffer.size)
                            if (opcode == 1) original.readFully(buffer, 0, count)
                            else input.readFully(buffer, 0, count)
                            result.write(buffer, 0, count)
                            left -= count
                        }
                        remaining -= length
                    }
                }
            }
        }
    }

    fun transfer(input: InputStream, output: OutputStream, limit: Long) {
        val buffer = ByteArray(65536)
        var remaining = limit
        while (true) {
            check(!Thread.currentThread().isInterrupted)
            val size = input.read(buffer)
            if (size < 0) break
            remaining -= size
            check(remaining >= 0)
            output.write(buffer, 0, size)
        }
        check(remaining == 0L)
    }
}
