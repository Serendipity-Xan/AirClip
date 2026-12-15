package com.airclip.airclip

import android.Manifest
import android.content.ContentUris
import android.content.Context
import android.content.pm.PackageManager
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.media.MediaMetadataRetriever
import android.net.Uri
import android.os.Build
import android.provider.MediaStore
import android.util.LruCache
import android.util.Size
import androidx.core.content.ContextCompat
import java.io.ByteArrayOutputStream
import kotlin.math.max
import kotlin.math.min

/**
 * Native MediaStore gallery index & thumbnail loader for AirClip.
 * Queries MediaStore Images and Video tables separately and merges results
 * so custom user albums and OEM ROM permission models work reliably.
 */
object AirClipMediaLibrary {

    const val ALL_BUCKET_ID = "__all__"
    private const val ROOT_BUCKET_ID = "__root__"
    private const val ROOT_BUCKET_NAME = "根目录"
    private const val THUMB_CACHE_MAX_BYTES = 12 * 1024 * 1024 // 12 MiB
    private const val THUMB_JPEG_QUALITY = 78

    private val thumbnailCache = object : LruCache<String, ByteArray>(THUMB_CACHE_MAX_BYTES) {
        override fun sizeOf(key: String, value: ByteArray): Int {
            return value.size.coerceAtLeast(1)
        }
    }

    private data class BucketAccumulator(
        val id: String,
        var name: String,
        var count: Int = 0,
        var coverId: Long = 0L,
        var coverKind: String = "image",
        var latestDateModified: Long = Long.MIN_VALUE,
        var latestId: Long = Long.MIN_VALUE
    )

    private data class RawMediaItem(
        val id: Long,
        val uri: String,
        val kind: String,
        val mimeType: String,
        val displayName: String,
        val size: Long,
        val durationMs: Long,
        val dateModified: Long,
        val bucketId: String,
        val bucketName: String
    ) {
        fun toMap(): Map<String, Any?> = mapOf(
            "id" to id,
            "uri" to uri,
            "kind" to kind,
            "mime_type" to mimeType,
            "display_name" to displayName,
            "size" to size,
            "duration_ms" to durationMs,
            "date_modified" to dateModified,
            "bucket_id" to bucketId,
            "bucket_name" to bucketName
        )
    }

    fun checkPermission(context: Context): Map<String, Any?> {
        val (granted, partial) = when {
            Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE -> {
                val hasImages = hasPerm(context, Manifest.permission.READ_MEDIA_IMAGES)
                val hasVideo = hasPerm(context, Manifest.permission.READ_MEDIA_VIDEO)
                val hasSelected = hasPerm(context, Manifest.permission.READ_MEDIA_VISUAL_USER_SELECTED)
                when {
                    hasImages || hasVideo -> Pair(true, false)
                    hasSelected -> Pair(true, true)
                    else -> Pair(false, false)
                }
            }
            Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU -> {
                val hasImages = hasPerm(context, Manifest.permission.READ_MEDIA_IMAGES)
                val hasVideo = hasPerm(context, Manifest.permission.READ_MEDIA_VIDEO)
                Pair(hasImages || hasVideo, false)
            }
            else -> {
                val hasStorage = hasPerm(context, Manifest.permission.READ_EXTERNAL_STORAGE)
                Pair(hasStorage, false)
            }
        }
        return mapOf(
            "granted" to granted,
            "partial" to partial
        )
    }

    fun requiredPermissions(): Array<String> {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            arrayOf(
                Manifest.permission.READ_MEDIA_IMAGES,
                Manifest.permission.READ_MEDIA_VIDEO
            )
        } else {
            arrayOf(Manifest.permission.READ_EXTERNAL_STORAGE)
        }
    }

    fun listBuckets(context: Context, filter: String = "all"): List<Map<String, Any?>> {
        val normalizedFilter = normalizeFilter(filter)
        val includeImages = normalizedFilter == "all" || normalizedFilter == "image"
        val includeVideos = normalizedFilter == "all" || normalizedFilter == "video"

        val buckets = LinkedHashMap<String, BucketAccumulator>()
        var allCount = 0
        var allCoverId = 0L
        var allCoverKind = if (normalizedFilter == "video") "video" else "image"
        var allLatestDate = Long.MIN_VALUE
        var allLatestId = Long.MIN_VALUE

        fun accumulateTable(contentUri: Uri, kind: String) {
            val bucketIdCol = if (kind == "video") {
                MediaStore.Video.Media.BUCKET_ID
            } else {
                MediaStore.Images.Media.BUCKET_ID
            }
            val bucketNameCol = if (kind == "video") {
                MediaStore.Video.Media.BUCKET_DISPLAY_NAME
            } else {
                MediaStore.Images.Media.BUCKET_DISPLAY_NAME
            }
            val projection = arrayOf(
                MediaStore.MediaColumns._ID,
                bucketIdCol,
                bucketNameCol,
                MediaStore.MediaColumns.DATE_MODIFIED
            )
            val sortOrder = "${MediaStore.MediaColumns.DATE_MODIFIED} DESC, ${MediaStore.MediaColumns._ID} DESC"

            runCatching {
                context.contentResolver.query(contentUri, projection, null, null, sortOrder)?.use { cursor ->
                    val idIdx = cursor.getColumnIndex(MediaStore.MediaColumns._ID)
                    val bucketIdIdx = cursor.getColumnIndex(bucketIdCol)
                    val bucketNameIdx = cursor.getColumnIndex(bucketNameCol)
                    val dateIdx = cursor.getColumnIndex(MediaStore.MediaColumns.DATE_MODIFIED)
                    if (idIdx < 0) return@use

                    while (cursor.moveToNext()) {
                        val id = cursor.getLong(idIdx)
                        val rawBucketId = if (bucketIdIdx >= 0) cursor.getString(bucketIdIdx)?.trim().orEmpty() else ""
                        val bucketId = rawBucketId.ifEmpty { ROOT_BUCKET_ID }
                        val rawBucketName = if (bucketNameIdx >= 0) cursor.getString(bucketNameIdx)?.trim().orEmpty() else ""
                        val bucketName = rawBucketName.ifEmpty { ROOT_BUCKET_NAME }
                        val dateModified = if (dateIdx >= 0) cursor.getLong(dateIdx) else 0L

                        allCount += 1
                        if (isNewer(dateModified, id, allLatestDate, allLatestId)) {
                            allLatestDate = dateModified
                            allLatestId = id
                            allCoverId = id
                            allCoverKind = kind
                        }

                        val acc = buckets.getOrPut(bucketId) {
                            BucketAccumulator(
                                id = bucketId,
                                name = bucketName
                            )
                        }
                        acc.count += 1
                        if (acc.name == ROOT_BUCKET_NAME && bucketName != ROOT_BUCKET_NAME) {
                            acc.name = bucketName
                        }
                        if (isNewer(dateModified, id, acc.latestDateModified, acc.latestId)) {
                            acc.latestDateModified = dateModified
                            acc.latestId = id
                            acc.coverId = id
                            acc.coverKind = kind
                        }
                    }
                }
            }
        }

        if (includeImages) {
            accumulateTable(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, "image")
        }
        if (includeVideos) {
            accumulateTable(MediaStore.Video.Media.EXTERNAL_CONTENT_URI, "video")
        }

        val allLabel = when (normalizedFilter) {
            "image" -> "全部图片"
            "video" -> "全部视频"
            else -> "全部照片与视频"
        }

        val result = ArrayList<Map<String, Any?>>(buckets.size + 1)
        result.add(
            mapOf(
                "id" to ALL_BUCKET_ID,
                "name" to allLabel,
                "count" to allCount,
                "cover_id" to allCoverId,
                "cover_kind" to allCoverKind
            )
        )

        val sortedBuckets = buckets.values.sortedWith(
            compareByDescending<BucketAccumulator> { it.count }
                .thenByDescending { it.latestDateModified }
                .thenBy { it.name.lowercase() }
        )

        for (bucket in sortedBuckets) {
            result.add(
                mapOf(
                    "id" to bucket.id,
                    "name" to bucket.name,
                    "count" to bucket.count,
                    "cover_id" to bucket.coverId,
                    "cover_kind" to bucket.coverKind
                )
            )
        }
        return result
    }

    fun listMediaItems(
        context: Context,
        bucketId: String,
        filter: String,
        offset: Int,
        limit: Int
    ): List<Map<String, Any?>> {
        val safeOffset = offset.coerceAtLeast(0)
        val safeLimit = limit.coerceIn(1, 500)
        val normalizedFilter = normalizeFilter(filter)
        val normalizedBucket = bucketId.trim().ifEmpty { ALL_BUCKET_ID }

        val includeImages = normalizedFilter == "all" || normalizedFilter == "image"
        val includeVideos = normalizedFilter == "all" || normalizedFilter == "video"

        val (selection, selectionArgs) = when (normalizedBucket) {
            ALL_BUCKET_ID -> Pair(null, null)
            ROOT_BUCKET_ID -> Pair(
                "${MediaStore.Images.Media.BUCKET_ID} IS NULL OR ${MediaStore.Images.Media.BUCKET_ID} = ''",
                null
            )
            else -> Pair(
                "${MediaStore.Images.Media.BUCKET_ID} = ?",
                arrayOf(normalizedBucket)
            )
        }

        if (includeImages && !includeVideos) {
            return queryImages(
                context = context,
                selection = selection,
                selectionArgs = selectionArgs,
                skip = safeOffset,
                take = safeLimit
            ).map { it.toMap() }
        }

        if (includeVideos && !includeImages) {
            return queryVideos(
                context = context,
                selection = selection,
                selectionArgs = selectionArgs,
                skip = safeOffset,
                take = safeLimit
            ).map { it.toMap() }
        }

        // For "all", reading top (offset + limit) from each already-sorted cursor
        // guarantees exact global ordering for [offset, offset + limit).
        val needCount = safeOffset + safeLimit
        val images = queryImages(
            context = context,
            selection = selection,
            selectionArgs = selectionArgs,
            skip = 0,
            take = needCount
        )
        val videos = queryVideos(
            context = context,
            selection = selection,
            selectionArgs = selectionArgs,
            skip = 0,
            take = needCount
        )

        val merged = mergeSortedMedia(images, videos, safeOffset, safeLimit)
        return merged.map { it.toMap() }
    }

    fun loadThumbnailBytes(
        context: Context,
        id: Long,
        kind: String,
        sizePx: Int = 256
    ): ByteArray? {
        if (id <= 0L) return null
        val isVideo = kind.equals("video", ignoreCase = true)
        val normalizedKind = if (isVideo) "video" else "image"
        val size = sizePx.coerceIn(64, 1024)
        val cacheKey = "$normalizedKind:$id:$size"

        thumbnailCache.get(cacheKey)?.let { return it }

        val contentUri = ContentUris.withAppendedId(
            if (isVideo) {
                MediaStore.Video.Media.EXTERNAL_CONTENT_URI
            } else {
                MediaStore.Images.Media.EXTERNAL_CONTENT_URI
            },
            id
        )

        var bitmap: Bitmap? = null
        return try {
            bitmap = decodeThumbnailBitmap(context, contentUri, id, isVideo, size) ?: return null
            val bytes = compressToJpeg(bitmap)
            if (bytes != null && bytes.isNotEmpty()) {
                thumbnailCache.put(cacheKey, bytes)
            }
            bytes
        } catch (_: Throwable) {
            null
        } finally {
            try {
                if (bitmap != null && !bitmap.isRecycled) {
                    bitmap.recycle()
                }
            } catch (_: Throwable) {
            }
        }
    }

    private fun queryImages(
        context: Context,
        selection: String?,
        selectionArgs: Array<String>?,
        skip: Int,
        take: Int
    ): List<RawMediaItem> {
        val projection = arrayOf(
            MediaStore.Images.Media._ID,
            MediaStore.Images.Media.MIME_TYPE,
            MediaStore.Images.Media.DISPLAY_NAME,
            MediaStore.Images.Media.SIZE,
            MediaStore.Images.Media.DATE_MODIFIED,
            MediaStore.Images.Media.BUCKET_ID,
            MediaStore.Images.Media.BUCKET_DISPLAY_NAME
        )
        val sortOrder = "${MediaStore.Images.Media.DATE_MODIFIED} DESC, ${MediaStore.Images.Media._ID} DESC"
        val items = ArrayList<RawMediaItem>(min(take, 128))

        runCatching {
            context.contentResolver.query(
                MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                sortOrder
            )?.use { cursor ->
                val idIdx = cursor.getColumnIndex(MediaStore.Images.Media._ID)
                val mimeIdx = cursor.getColumnIndex(MediaStore.Images.Media.MIME_TYPE)
                val nameIdx = cursor.getColumnIndex(MediaStore.Images.Media.DISPLAY_NAME)
                val sizeIdx = cursor.getColumnIndex(MediaStore.Images.Media.SIZE)
                val dateIdx = cursor.getColumnIndex(MediaStore.Images.Media.DATE_MODIFIED)
                val bucketIdIdx = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_ID)
                val bucketNameIdx = cursor.getColumnIndex(MediaStore.Images.Media.BUCKET_DISPLAY_NAME)
                if (idIdx < 0) return@use

                if (skip > 0 && !cursor.moveToPosition(skip - 1)) {
                    return@use
                }

                while (items.size < take && cursor.moveToNext()) {
                    val id = cursor.getLong(idIdx)
                    val uri = ContentUris.withAppendedId(
                        MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
                        id
                    ).toString()
                    val mime = if (mimeIdx >= 0) cursor.getString(mimeIdx)?.trim().orEmpty() else ""
                    val name = if (nameIdx >= 0) cursor.getString(nameIdx)?.trim().orEmpty() else ""
                    val size = if (sizeIdx >= 0) cursor.getLong(sizeIdx).coerceAtLeast(0L) else 0L
                    val dateModified = if (dateIdx >= 0) cursor.getLong(dateIdx) else 0L
                    val rawBucketId = if (bucketIdIdx >= 0) cursor.getString(bucketIdIdx)?.trim().orEmpty() else ""
                    val rawBucketName = if (bucketNameIdx >= 0) cursor.getString(bucketNameIdx)?.trim().orEmpty() else ""

                    items.add(
                        RawMediaItem(
                            id = id,
                            uri = uri,
                            kind = "image",
                            mimeType = mime.ifEmpty { "image/*" },
                            displayName = name.ifEmpty { "IMG_$id" },
                            size = size,
                            durationMs = 0L,
                            dateModified = dateModified,
                            bucketId = rawBucketId.ifEmpty { ROOT_BUCKET_ID },
                            bucketName = rawBucketName.ifEmpty { ROOT_BUCKET_NAME }
                        )
                    )
                }
            }
        }
        return items
    }

    private fun queryVideos(
        context: Context,
        selection: String?,
        selectionArgs: Array<String>?,
        skip: Int,
        take: Int
    ): List<RawMediaItem> {
        val projection = arrayOf(
            MediaStore.Video.Media._ID,
            MediaStore.Video.Media.MIME_TYPE,
            MediaStore.Video.Media.DISPLAY_NAME,
            MediaStore.Video.Media.SIZE,
            MediaStore.Video.Media.DURATION,
            MediaStore.Video.Media.DATE_MODIFIED,
            MediaStore.Video.Media.BUCKET_ID,
            MediaStore.Video.Media.BUCKET_DISPLAY_NAME
        )
        val sortOrder = "${MediaStore.Video.Media.DATE_MODIFIED} DESC, ${MediaStore.Video.Media._ID} DESC"
        val items = ArrayList<RawMediaItem>(min(take, 128))

        runCatching {
            context.contentResolver.query(
                MediaStore.Video.Media.EXTERNAL_CONTENT_URI,
                projection,
                selection,
                selectionArgs,
                sortOrder
            )?.use { cursor ->
                val idIdx = cursor.getColumnIndex(MediaStore.Video.Media._ID)
                val mimeIdx = cursor.getColumnIndex(MediaStore.Video.Media.MIME_TYPE)
                val nameIdx = cursor.getColumnIndex(MediaStore.Video.Media.DISPLAY_NAME)
                val sizeIdx = cursor.getColumnIndex(MediaStore.Video.Media.SIZE)
                val durationIdx = cursor.getColumnIndex(MediaStore.Video.Media.DURATION)
                val dateIdx = cursor.getColumnIndex(MediaStore.Video.Media.DATE_MODIFIED)
                val bucketIdIdx = cursor.getColumnIndex(MediaStore.Video.Media.BUCKET_ID)
                val bucketNameIdx = cursor.getColumnIndex(MediaStore.Video.Media.BUCKET_DISPLAY_NAME)
                if (idIdx < 0) return@use

                if (skip > 0 && !cursor.moveToPosition(skip - 1)) {
                    return@use
                }

                while (items.size < take && cursor.moveToNext()) {
                    val id = cursor.getLong(idIdx)
                    val uri = ContentUris.withAppendedId(
                        MediaStore.Video.Media.EXTERNAL_CONTENT_URI,
                        id
                    ).toString()
                    val mime = if (mimeIdx >= 0) cursor.getString(mimeIdx)?.trim().orEmpty() else ""
                    val name = if (nameIdx >= 0) cursor.getString(nameIdx)?.trim().orEmpty() else ""
                    val size = if (sizeIdx >= 0) cursor.getLong(sizeIdx).coerceAtLeast(0L) else 0L
                    val durationMs = if (durationIdx >= 0) cursor.getLong(durationIdx).coerceAtLeast(0L) else 0L
                    val dateModified = if (dateIdx >= 0) cursor.getLong(dateIdx) else 0L
                    val rawBucketId = if (bucketIdIdx >= 0) cursor.getString(bucketIdIdx)?.trim().orEmpty() else ""
                    val rawBucketName = if (bucketNameIdx >= 0) cursor.getString(bucketNameIdx)?.trim().orEmpty() else ""

                    items.add(
                        RawMediaItem(
                            id = id,
                            uri = uri,
                            kind = "video",
                            mimeType = mime.ifEmpty { "video/*" },
                            displayName = name.ifEmpty { "VID_$id" },
                            size = size,
                            durationMs = durationMs,
                            dateModified = dateModified,
                            bucketId = rawBucketId.ifEmpty { ROOT_BUCKET_ID },
                            bucketName = rawBucketName.ifEmpty { ROOT_BUCKET_NAME }
                        )
                    )
                }
            }
        }
        return items
    }

    private fun mergeSortedMedia(
        images: List<RawMediaItem>,
        videos: List<RawMediaItem>,
        offset: Int,
        limit: Int
    ): List<RawMediaItem> {
        val result = ArrayList<RawMediaItem>(min(limit, images.size + videos.size))
        var i = 0
        var j = 0
        var skipped = 0

        while ((i < images.size || j < videos.size) && result.size < limit) {
            val next: RawMediaItem = when {
                i >= images.size -> videos[j++]
                j >= videos.size -> images[i++]
                isNewer(
                    images[i].dateModified,
                    images[i].id,
                    videos[j].dateModified,
                    videos[j].id
                ) -> images[i++]
                else -> videos[j++]
            }
            if (skipped < offset) {
                skipped += 1
            } else {
                result.add(next)
            }
        }
        return result
    }

    private fun decodeThumbnailBitmap(
        context: Context,
        uri: Uri,
        id: Long,
        isVideo: Boolean,
        size: Int
    ): Bitmap? {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val loaded = runCatching {
                context.contentResolver.loadThumbnail(uri, Size(size, size), null)
            }.getOrNull()
            if (loaded != null) {
                return scaleDownIfNeeded(loaded, size)
            }
        } else {
            @Suppress("DEPRECATION")
            val legacy = runCatching {
                if (isVideo) {
                    MediaStore.Video.Thumbnails.getThumbnail(
                        context.contentResolver,
                        id,
                        MediaStore.Video.Thumbnails.MINI_KIND,
                        null
                    )
                } else {
                    MediaStore.Images.Thumbnails.getThumbnail(
                        context.contentResolver,
                        id,
                        MediaStore.Images.Thumbnails.MINI_KIND,
                        null
                    )
                }
            }.getOrNull()
            if (legacy != null) {
                return scaleDownIfNeeded(legacy, size)
            }
        }

        // Fallback decoder for edge-case files where MediaStore thumbnail generation fails.
        return if (isVideo) {
            decodeVideoFrameFallback(context, uri, size)
        } else {
            decodeImageStreamFallback(context, uri, size)
        }
    }

    private fun decodeImageStreamFallback(context: Context, uri: Uri, targetSize: Int): Bitmap? {
        return runCatching {
            val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            context.contentResolver.openInputStream(uri)?.use { stream ->
                BitmapFactory.decodeStream(stream, null, bounds)
            }
            val srcW = bounds.outWidth
            val srcH = bounds.outHeight
            if (srcW <= 0 || srcH <= 0) return null

            var sampleSize = 1
            while ((srcW / sampleSize) > targetSize * 2 && (srcH / sampleSize) > targetSize * 2) {
                sampleSize *= 2
            }

            val opts = BitmapFactory.Options().apply {
                inSampleSize = sampleSize
                inPreferredConfig = Bitmap.Config.RGB_565
            }
            val decoded = context.contentResolver.openInputStream(uri)?.use { stream ->
                BitmapFactory.decodeStream(stream, null, opts)
            } ?: return null
            scaleDownIfNeeded(decoded, targetSize)
        }.getOrNull()
    }

    private fun decodeVideoFrameFallback(context: Context, uri: Uri, targetSize: Int): Bitmap? {
        val retriever = MediaMetadataRetriever()
        return try {
            retriever.setDataSource(context, uri)
            val frame = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O_MR1) {
                retriever.getScaledFrameAtTime(
                    0L,
                    MediaMetadataRetriever.OPTION_CLOSEST_SYNC,
                    targetSize,
                    targetSize
                )
            } else {
                retriever.getFrameAtTime(0L, MediaMetadataRetriever.OPTION_CLOSEST_SYNC)
            }
            frame?.let { scaleDownIfNeeded(it, targetSize) }
        } catch (_: Throwable) {
            null
        } finally {
            runCatching { retriever.release() }
        }
    }

    private fun scaleDownIfNeeded(bitmap: Bitmap, maxEdge: Int): Bitmap {
        val w = bitmap.width
        val h = bitmap.height
        val longest = max(w, h)
        if (longest.toFloat() <= maxEdge * 1.5f || w <= 0 || h <= 0) {
            return bitmap
        }
        val scale = maxEdge.toFloat() / longest.toFloat()
        val dstW = (w * scale).toInt().coerceAtLeast(1)
        val dstH = (h * scale).toInt().coerceAtLeast(1)
        return try {
            val scaled = Bitmap.createScaledBitmap(bitmap, dstW, dstH, true)
            if (scaled !== bitmap && !bitmap.isRecycled) {
                bitmap.recycle()
            }
            scaled
        } catch (_: Throwable) {
            bitmap
        }
    }

    private fun compressToJpeg(bitmap: Bitmap): ByteArray? {
        val out = ByteArrayOutputStream()
        val ok = bitmap.compress(Bitmap.CompressFormat.JPEG, THUMB_JPEG_QUALITY, out)
        return if (ok) out.toByteArray() else null
    }

    private fun isNewer(
        dateA: Long,
        idA: Long,
        dateB: Long,
        idB: Long
    ): Boolean {
        return dateA > dateB || (dateA == dateB && idA >= idB)
    }

    private fun normalizeFilter(filter: String): String {
        return when (filter.trim().lowercase()) {
            "image", "images", "photo", "photos" -> "image"
            "video", "videos" -> "video"
            else -> "all"
        }
    }

    private fun hasPerm(context: Context, permission: String): Boolean {
        return ContextCompat.checkSelfPermission(context, permission) == PackageManager.PERMISSION_GRANTED
    }
}
