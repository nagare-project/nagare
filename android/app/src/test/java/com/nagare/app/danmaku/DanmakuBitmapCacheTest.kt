package com.nagare.app.danmaku

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DanmakuBitmapCacheTest {

    private data class FakeBitmap(val id: Int, val bytes: Long)

    @Test
    fun entryCap256EvictsLruPreservesMruAndZeroLeakOnClear() {
        val evicted = mutableListOf<FakeBitmap>()
        val cache = DanmakuLruCache<FakeBitmap>(
            maxEntries = DanmakuDefaults.CACHE_MAX_ENTRIES,
            maxBytes = DanmakuDefaults.CACHE_MAX_BYTES,
            byteSizeOf = { it.bytes },
            onEvict = { evicted.add(it) },
        )

        // Fill all 256 slots: zero evictions.
        for (i in 1..256) {
            assertTrue(cache.put("k-$i", FakeBitmap(i, 1024L)))
        }
        assertEquals(256, cache.size)
        assertEquals(256L * 1024L, cache.currentBytes)
        assertEquals(0, evicted.size)

        // Access k-1 to promote it to MRU; true LRU victim is now k-2.
        assertEquals(1, cache.get("k-1")?.id)

        // Insert 257th item: must evict k-2 and keep k-1.
        assertTrue(cache.put("k-257", FakeBitmap(257, 1024L)))
        assertEquals(256, cache.size)
        assertEquals(1, evicted.size)
        assertEquals(2, evicted.last().id)
        assertEquals(1, cache.get("k-1")?.id)
        assertNull(cache.get("k-2"))

        // In-place replacement of existing key: evicts old value, keeps entry count at 256.
        assertTrue(cache.put("k-3", FakeBitmap(999, 2048L)))
        assertEquals(256, cache.size)
        assertEquals(2, evicted.size)
        assertEquals(3, evicted.last().id)
        assertEquals(999, cache.get("k-3")?.id)
        assertEquals(255L * 1024L + 2048L, cache.currentBytes)

        // Clear must evict every remaining item exactly once (zero leak).
        cache.clear()
        assertEquals(0, cache.size)
        assertEquals(0L, cache.currentBytes)
        assertEquals(256 + 2, evicted.size)
    }

    @Test
    fun byteBudgetCapEvictsMultipleLruEntriesAndTracksExactBytes() {
        val evicted = mutableListOf<FakeBitmap>()
        val cache = DanmakuLruCache<FakeBitmap>(
            maxEntries = 256,
            maxBytes = 1024L,
            byteSizeOf = { it.bytes },
            onEvict = { evicted.add(it) },
        )

        assertTrue(cache.put("a", FakeBitmap(1, 256L)))
        assertTrue(cache.put("b", FakeBitmap(2, 256L)))
        assertTrue(cache.put("c", FakeBitmap(3, 256L)))
        assertTrue(cache.put("d", FakeBitmap(4, 256L)))
        assertEquals(4, cache.size)
        assertEquals(1024L, cache.currentBytes)
        assertEquals(0, evicted.size)

        // Promote "a" to MRU; LRU order is now b, c, d, a.
        assertEquals(1, cache.get("a")?.id)

        // Insert 512-byte item: must evict b and c (512 bytes freed) to stay within 1024-byte budget.
        assertTrue(cache.put("e", FakeBitmap(5, 512L)))
        assertEquals(3, cache.size)
        assertEquals(1024L, cache.currentBytes)
        assertEquals(listOf(2, 3), evicted.map { it.id })
        assertNull(cache.get("b"))
        assertNull(cache.get("c"))
        assertEquals(4, cache.get("d")?.id)
        assertEquals(1, cache.get("a")?.id)
        assertEquals(5, cache.get("e")?.id)

        // Single entry larger than maxBytes is rejected cleanly without disturbing existing entries.
        val oversized = FakeBitmap(99, 2048L)
        assertFalse(cache.put("huge", oversized))
        assertEquals(3, cache.size)
        assertEquals(1024L, cache.currentBytes)
        assertEquals(2, evicted.size)
    }

    @Test
    fun defaultSixteenMiBBudgetEnforced() {
        assertEquals(16L * 1024L * 1024L, DanmakuDefaults.CACHE_MAX_BYTES)
        assertEquals(256, DanmakuDefaults.CACHE_MAX_ENTRIES)

        val evicted = mutableListOf<FakeBitmap>()
        val cache = DanmakuLruCache<FakeBitmap>(
            byteSizeOf = { it.bytes },
            onEvict = { evicted.add(it) },
        )

        val oneMiB = 1024L * 1024L
        for (i in 1..20) {
            assertTrue(cache.put("m-$i", FakeBitmap(i, oneMiB)))
        }
        assertEquals(16, cache.size)
        assertEquals(16L * oneMiB, cache.currentBytes)
        assertEquals(listOf(1, 2, 3, 4), evicted.map { it.id })

        cache.clear()
        assertEquals(0, cache.size)
        assertEquals(0L, cache.currentBytes)
        assertEquals(20, evicted.size)
    }

    @Test
    fun removeAndSameInstancePutHandleEvictionCleanly() {
        val evicted = mutableListOf<FakeBitmap>()
        val cache = DanmakuLruCache<FakeBitmap>(
            maxEntries = 4,
            maxBytes = 1024L,
            byteSizeOf = { it.bytes },
            onEvict = { evicted.add(it) },
        )

        val item = FakeBitmap(7, 200L)
        assertTrue(cache.put("same", item))
        // Re-inserting the exact same instance must not trigger eviction on itself.
        assertTrue(cache.put("same", item))
        assertEquals(1, cache.size)
        assertEquals(200L, cache.currentBytes)
        assertEquals(0, evicted.size)

        assertTrue(cache.remove("same"))
        assertFalse(cache.remove("same"))
        assertEquals(0, cache.size)
        assertEquals(0L, cache.currentBytes)
        assertEquals(listOf(7), evicted.map { it.id })
    }

    @Test(expected = IllegalArgumentException::class)
    fun rejectsNonPositiveMaxEntries() {
        DanmakuLruCache<FakeBitmap>(maxEntries = 0, maxBytes = 1024L, byteSizeOf = { it.bytes })
    }

    @Test(expected = IllegalArgumentException::class)
    fun rejectsNonPositiveMaxBytes() {
        DanmakuLruCache<FakeBitmap>(maxEntries = 16, maxBytes = 0L, byteSizeOf = { it.bytes })
    }
}
