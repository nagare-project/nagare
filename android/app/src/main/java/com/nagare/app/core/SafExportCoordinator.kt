package com.nagare.app.core

import android.content.Context
import android.net.Uri
import android.provider.DocumentsContract
import androidx.documentfile.provider.DocumentFile
import java.net.Proxy
import java.security.MessageDigest
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody

@Serializable
data class SafExportClaimItem(
    val ticket: String,
    val jobId: String,
    val generation: Long,
    val fileIdx: Int,
    val fileName: String,
    val byteLength: Long,
    val sha256: String,
    val grantKey: String,
    val expiresAtMs: Long,
) {
    override fun toString(): String =
        "SafExportClaimItem(jobId=$jobId, generation=$generation, fileIdx=$fileIdx, byteLength=$byteLength, ticket=[REDACTED])"
}

@Serializable
data class SafExportClaimEnvelope(
    val success: Boolean = false,
    val data: SafExportClaimData? = null,
)

@Serializable
data class SafExportClaimData(
    val item: SafExportClaimItem? = null,
)

@Serializable
data class SafExportReceipt(
    val tempUri: String? = null,
    val publishedUri: String? = null,
    val sha256: String? = null,
    val errorCode: String? = null,
) {
    override fun toString(): String =
        "SafExportReceipt(hasTemp=${tempUri != null}, hasPublished=${publishedUri != null}, errorCode=$errorCode)"
}

/**
 * Coordinates Android SAF document exports against Go's authenticated loopback ticket endpoints:
 * claim -> create temp document -> bounded stream + SHA-256 -> rename -> verify -> report result.
 *
 * Tickets, URIs, and tree grants are never written to logs.
 */
class SafExportCoordinator(
    private val context: Context,
    private val endpointProvider: () -> CoreEndpoint?,
    private val resolveTreeUri: (grantKey: String) -> Uri?,
    private val httpClient: OkHttpClient = defaultLoopbackClient(),
    private val json: Json = Json { ignoreUnknownKeys = true },
) {
    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()
    private val prefs = context.getSharedPreferences("nagare_saf_exports", Context.MODE_PRIVATE)
    private val exportMutex = Mutex()

    suspend fun exportNextIfPending(): Boolean = withContext(Dispatchers.IO) {
        if (!exportMutex.tryLock()) return@withContext false
        try {
            val ep = endpointProvider() ?: return@withContext false
            val baseOrigin = strictLoopbackOrigin(ep.baseUrl) ?: return@withContext false
            val item = claimNext(baseOrigin, ep.token) ?: return@withContext false
            if (!isValidTicket(item.ticket) ||
                item.fileIdx < 0 ||
                item.byteLength < 0 ||
                !SHA256_REGEX.matches(item.sha256)
            ) {
                return@withContext false
            }

            val treeUri = resolveTreeUri(item.grantKey)
            if (treeUri == null || treeUri.scheme != "content") {
                reportResult(baseOrigin, ep.token, item.ticket, SafExportReceipt(errorCode = ERR_AUTH_REVOKED))
                return@withContext true
            }

            val safeName = sanitizeDisplayFileName(item.fileName, item.fileIdx)
            val safeJobId = sanitizeJobToken(item.jobId)
            val tempName = ".nagare-tmp-${safeJobId}-${item.fileIdx}-$safeName".take(MAX_FILENAME_BYTES)
            val mapKey = "${safeJobId}:${item.generation}:${item.fileIdx}"
            val treeKey = "$mapKey:tree"

            val tempDoc = try {
                val treeDoc = DocumentFile.fromTreeUri(context, treeUri)
                if (treeDoc == null || !treeDoc.canWrite()) {
                    reportResult(baseOrigin, ep.token, item.ticket, SafExportReceipt(errorCode = ERR_AUTH_REVOKED))
                    return@withContext true
                }
                val savedTree = prefs.getString(treeKey, null)
                val existingUri = if (savedTree == treeUri.toString()) {
                    prefs.getString(mapKey, null)?.let { Uri.parse(it) }
                        ?.takeIf { it.scheme == "content" && it.authority == treeUri.authority }
                } else {
                    null
                }
                existingUri?.let { DocumentFile.fromSingleUri(context, it) }?.takeIf { it.exists() }
                    ?: treeDoc.createFile("application/octet-stream", tempName)
            } catch (_: SecurityException) {
                reportResult(baseOrigin, ep.token, item.ticket, SafExportReceipt(errorCode = ERR_AUTH_REVOKED))
                return@withContext true
            }
            if (tempDoc == null) {
                reportResult(baseOrigin, ep.token, item.ticket, SafExportReceipt(errorCode = ERR_EXPORT_FAILED))
                return@withContext true
            }
            prefs.edit()
                .putString(mapKey, tempDoc.uri.toString())
                .putString(treeKey, treeUri.toString())
                .apply()

            val digest = try {
                streamToDocumentAndHash(baseOrigin, ep.token, item.ticket, tempDoc.uri, item.byteLength)
            } catch (_: SecurityException) {
                reportResult(
                    baseOrigin,
                    ep.token,
                    item.ticket,
                    SafExportReceipt(tempUri = tempDoc.uri.toString(), errorCode = ERR_AUTH_REVOKED),
                )
                return@withContext true
            } catch (_: Exception) {
                reportResult(
                    baseOrigin,
                    ep.token,
                    item.ticket,
                    SafExportReceipt(tempUri = tempDoc.uri.toString(), errorCode = ERR_EXPORT_FAILED),
                )
                return@withContext true
            }

            if (!digest.equals(item.sha256, ignoreCase = true)) {
                reportResult(
                    baseOrigin,
                    ep.token,
                    item.ticket,
                    SafExportReceipt(tempUri = tempDoc.uri.toString(), errorCode = ERR_EXPORT_FAILED),
                )
                return@withContext true
            }

            // Never report a hidden `.nagare-tmp-*` file as published success.
            val publishedUri = try {
                DocumentsContract.renameDocument(context.contentResolver, tempDoc.uri, safeName)
            } catch (_: SecurityException) {
                reportResult(
                    baseOrigin,
                    ep.token,
                    item.ticket,
                    SafExportReceipt(tempUri = tempDoc.uri.toString(), errorCode = ERR_AUTH_REVOKED),
                )
                return@withContext true
            } catch (_: Exception) {
                null
            }
            if (publishedUri == null) {
                reportResult(
                    baseOrigin,
                    ep.token,
                    item.ticket,
                    SafExportReceipt(tempUri = tempDoc.uri.toString(), errorCode = ERR_EXPORT_FAILED),
                )
                return@withContext true
            }

            val verified = verifyDocumentSha256(publishedUri, item.byteLength, item.sha256)
            if (!verified) {
                reportResult(
                    baseOrigin,
                    ep.token,
                    item.ticket,
                    SafExportReceipt(tempUri = tempDoc.uri.toString(), errorCode = ERR_EXPORT_FAILED),
                )
                return@withContext true
            }

            val reported = reportResult(
                baseOrigin,
                ep.token,
                item.ticket,
                SafExportReceipt(
                    tempUri = tempDoc.uri.toString(),
                    publishedUri = publishedUri.toString(),
                    sha256 = digest,
                ),
            )
            if (reported) {
                prefs.edit().remove(mapKey).remove(treeKey).apply()
            }
            true
        } finally {
            exportMutex.unlock()
        }
    }

    private fun claimNext(baseOrigin: String, token: String): SafExportClaimItem? {
        val req = Request.Builder()
            .url("$baseOrigin/api/mobile/exports/claim")
            .header("X-Nagare-Token", token)
            .post("{}".toRequestBody(jsonMediaType))
            .build()
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) return null
            val body = resp.body?.string() ?: return null
            return try {
                json.decodeFromString(SafExportClaimEnvelope.serializer(), body).data?.item
            } catch (_: Exception) {
                null
            }
        }
    }

    private suspend fun streamToDocumentAndHash(
        baseOrigin: String,
        token: String,
        ticket: String,
        uri: Uri,
        expectedLen: Long,
    ): String = withContext(Dispatchers.IO) {
        val req = Request.Builder()
            .url("$baseOrigin/api/mobile/exports/$ticket/content")
            .header("X-Nagare-Token", token)
            .get()
            .build()
        val md = MessageDigest.getInstance("SHA-256")
        var total = 0L
        httpClient.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) {
                error("export content fetch failed: HTTP ${resp.code}")
            }
            val input = resp.body?.byteStream() ?: error("empty export body")
            val output = context.contentResolver.openOutputStream(uri, "wt")
                ?: throw SecurityException("unable to open SAF output stream")
            input.use { src ->
                output.use { dst ->
                    val buf = ByteArray(64 * 1024)
                    while (true) {
                        coroutineContext.ensureActive()
                        val n = src.read(buf)
                        if (n < 0) break
                        total += n
                        if (total > expectedLen) {
                            error("export stream exceeded declared byteLength")
                        }
                        md.update(buf, 0, n)
                        dst.write(buf, 0, n)
                    }
                    dst.flush()
                }
            }
        }
        if (total != expectedLen) {
            error("export stream length mismatch")
        }
        md.digest().joinToString("") { "%02x".format(it) }
    }

    private fun verifyDocumentSha256(uri: Uri, expectedLen: Long, expectedSha: String): Boolean {
        return try {
            val md = MessageDigest.getInstance("SHA-256")
            var total = 0L
            context.contentResolver.openInputStream(uri)?.use { input ->
                val buf = ByteArray(64 * 1024)
                while (true) {
                    val n = input.read(buf)
                    if (n < 0) break
                    total += n
                    if (total > expectedLen) return false
                    md.update(buf, 0, n)
                }
            } ?: return false
            val got = md.digest().joinToString("") { "%02x".format(it) }
            total == expectedLen && got.equals(expectedSha, ignoreCase = true)
        } catch (_: Exception) {
            false
        }
    }

    private fun reportResult(baseOrigin: String, token: String, ticket: String, receipt: SafExportReceipt): Boolean {
        if (!isValidTicket(ticket)) return false
        val body = json.encodeToString(SafExportReceipt.serializer(), receipt)
        val req = Request.Builder()
            .url("$baseOrigin/api/mobile/exports/$ticket/result")
            .header("X-Nagare-Token", token)
            .post(body.toRequestBody(jsonMediaType))
            .build()
        return try {
            httpClient.newCall(req).execute().use { resp -> resp.isSuccessful }
        } catch (_: Exception) {
            false
        }
    }

    companion object {
        const val ERR_AUTH_REVOKED = "ERR_EXPORT_AUTH_REVOKED"
        const val ERR_EXPORT_FAILED = "ERR_COMMIT_FAILED"
        private const val MAX_FILENAME_BYTES = 200
        private val TICKET_REGEX = Regex("^[0-9a-f]{32}$")
        private val SHA256_REGEX = Regex("^[0-9a-fA-F]{64}$")
        private val SAFE_JOB_REGEX = Regex("[^A-Za-z0-9_-]")
        private val BAD_NAME_CHARS = Regex("""[<>:"/\\|?*\u0000-\u001F\u202D-\u202E\u2066-\u2069]""")

        private fun defaultLoopbackClient(): OkHttpClient = OkHttpClient.Builder()
            .proxy(Proxy.NO_PROXY)
            .followRedirects(false)
            .followSslRedirects(false)
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(60, TimeUnit.SECONDS)
            .writeTimeout(60, TimeUnit.SECONDS)
            .build()

        internal fun isValidTicket(ticket: String): Boolean = TICKET_REGEX.matches(ticket)

        internal fun strictLoopbackOrigin(baseUrl: String): String? {
            val u = baseUrl.trim().toHttpUrlOrNull() ?: return null
            if (u.scheme != "http") return null
            if (u.host != "127.0.0.1" && u.host != "localhost") return null
            if (u.username.isNotEmpty() || u.password.isNotEmpty()) return null
            if (u.encodedPath != "/" || u.query != null || u.fragment != null) return null
            return "http://${u.host}:${u.port}"
        }

        internal fun sanitizeDisplayFileName(raw: String, fileIdx: Int): String {
            val leaf = raw.substringAfterLast('/').substringAfterLast('\\')
            val cleaned = BAD_NAME_CHARS.replace(leaf, "_").trim().trimEnd('.', ' ')
            if (cleaned.isEmpty() || cleaned == "." || cleaned == "..") {
                return "export-$fileIdx.bin"
            }
            return cleaned.take(180)
        }

        internal fun sanitizeJobToken(raw: String): String =
            SAFE_JOB_REGEX.replace(raw, "_").take(32).ifEmpty { "job" }
    }
}
