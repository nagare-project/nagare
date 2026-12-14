package com.nagare.app.danmaku

/**
 * Dual-bounded O(1) LRU cache enforcing BOTH an entry count cap ([maxEntries]) and an explicit
 * byte budget ([maxBytes]).
 *
 * Backed by an access-order [LinkedHashMap] with pure Kotlin callbacks so JVM unit tests can
 * verify exact eviction, MRU promotion, replacement, and zero-leak cleanup without Android
 * framework dependencies.
 */
class DanmakuLruCache<V : Any>(
    val maxEntries: Int = DanmakuDefaults.CACHE_MAX_ENTRIES,
    val maxBytes: Long = DanmakuDefaults.CACHE_MAX_BYTES,
    private val byteSizeOf: (V) -> Long,
    private val onEvict: (V) -> Unit = {},
) {
    init {
        require(maxEntries > 0) { "maxEntries must be positive, got $maxEntries" }
        require(maxBytes > 0L) { "maxBytes must be positive, got $maxBytes" }
    }

    private class Entry<V>(val value: V, val bytes: Long)

    private val map = LinkedHashMap<String, Entry<V>>(
        minOf(maxEntries, 256).coerceAtLeast(16),
        0.75f,
        true,
    )

    var currentBytes: Long = 0L
        private set

    val size: Int
        get() = map.size

    fun get(key: String): V? = map[key]?.value

    /**
     * Inserts or replaces [key] with [value], evicting least-recently-used entries as needed
     * to satisfy both [maxEntries] and [maxBytes].
     *
     * Returns `false` (without storing [value] or invoking [onEvict] on [value]) if the single
     * entry's byte size exceeds [maxBytes].
     */
    fun put(key: String, value: V): Boolean {
        val bytes = byteSizeOf(value).coerceAtLeast(0L)
        if (bytes > maxBytes) {
            return false
        }

        val existing = map.remove(key)
        if (existing != null) {
            currentBytes -= existing.bytes
            if (existing.value !== value) {
                onEvict(existing.value)
            }
        }

        evictForInsert(bytes)

        map[key] = Entry(value, bytes)
        currentBytes += bytes
        return true
    }

    fun remove(key: String): Boolean {
        val existing = map.remove(key) ?: return false
        currentBytes -= existing.bytes
        onEvict(existing.value)
        return true
    }

    fun clear() {
        if (map.isEmpty()) {
            currentBytes = 0L
            return
        }
        val victims = ArrayList<V>(map.size)
        for (entry in map.values) {
            victims.add(entry.value)
        }
        map.clear()
        currentBytes = 0L
        for (victim in victims) {
            onEvict(victim)
        }
    }

    private fun evictForInsert(incomingBytes: Long) {
        val iterator = map.entries.iterator()
        while (iterator.hasNext() && (map.size >= maxEntries || currentBytes + incomingBytes > maxBytes)) {
            val victim = iterator.next().value
            iterator.remove()
            currentBytes -= victim.bytes
            onEvict(victim.value)
        }
    }
}

internal fun buildDanmakuGlyphKey(
    color: Int,
    fontSizePx: Float,
    outlinePx: Float,
    fontName: String,
    text: String,
): String {
    val fontSizeTenths = (fontSizePx * 10f).toInt()
    val outlineHundredths = (outlinePx * 100f).toInt()
    return "$color|$fontSizeTenths|$outlineHundredths|${fontName.length}:$fontName|$text"
}
