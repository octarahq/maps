package com.octara.maps.ui.screens.navigation

import com.octara.maps.types.LegType
import com.octara.maps.types.ParsedTrip
import com.octara.maps.types.RouteType
import com.octara.maps.types.TripLeg
import com.octara.maps.ui.components.distanceToString
import com.octara.maps.ui.components.formatTimeString
import java.time.Instant
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.LocalTime
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.asin
import kotlin.math.cos
import kotlin.math.hypot
import kotlin.math.max
import kotlin.math.min
import kotlin.math.sin
import kotlin.math.sqrt

data class LegPlatformHint(
    val ref: String? = null,
    val exitSide: String? = null
)

data class NavigationProgress(
    val activeLegIndex: Int,
    val activeStopPosition: Int?,
    val isAtStop: Boolean,
    val isAlightingSoon: Boolean,
    val stopsRemaining: Int?,
    val nextActionTitle: String,
    val nextActionSubtitle: String?,
    val remainingMinutes: Int,
    val arrivalTimeText: String,
    val adjustedLegs: List<TripLeg>,
    val gpsSynced: Boolean,
    val hasBoarded: Boolean = false
)

data class StopNode(
    val lat: Double,
    val lon: Double,
    val arrMillis: Long?,
    val depMillis: Long?
)

class LegGpsTrackState {
    var lastAtStop: Int? = null
    var lastAtStopMillis: Long = 0L
    var stoppedAtStopMillis: Long? = null
    var furthestStop: Int = 0
    var hasLeftStart: Boolean = false
    var dwellMinDistToPrev: Float? = null
    var dwellRefDistToNext: Float? = null
    var lastFixLat: Double? = null
    var lastFixLon: Double? = null
    var lastFixMovedMillis: Long = 0L
    val visitedStops: MutableSet<Int> = mutableSetOf()
    val observedDepartures: MutableMap<Int, Long> = mutableMapOf()
    val plannedAtDeparture: MutableMap<Int, Long> = mutableMapOf()
    val missedTripIndices: MutableSet<Long> = mutableSetOf()

    fun reset() {
        lastAtStop = null
        lastAtStopMillis = 0L
        stoppedAtStopMillis = null
        furthestStop = 0
        hasLeftStart = false
        dwellMinDistToPrev = null
        dwellRefDistToNext = null
        lastFixLat = null
        lastFixLon = null
        lastFixMovedMillis = 0L
        visitedStops.clear()
        observedDepartures.clear()
        plannedAtDeparture.clear()
        missedTripIndices.clear()
    }
}

class NavigationSessionTracker {
    var maxReachedLegIndex: Int = 0
    val legStates: MutableMap<Int, LegGpsTrackState> = mutableMapOf()

    fun stateForLeg(legIndex: Int): LegGpsTrackState =
        legStates.getOrPut(legIndex) { LegGpsTrackState() }

    fun resetForResync() {
        maxReachedLegIndex = 0
        legStates.values.forEach { it.reset() }
    }

    fun syncAfterTripRecalculation(oldTrip: ParsedTrip, newTrip: ParsedTrip, activeLegIndex: Int) {
        for (idx in activeLegIndex..newTrip.legs.lastIndex) {
            val oldLeg = oldTrip.legs.getOrNull(idx)
            val newLeg = newTrip.legs.getOrNull(idx) ?: continue
            val scheduleChanged = oldLeg == null ||
                oldLeg.tripIndex != newLeg.tripIndex ||
                oldLeg.departureTime != newLeg.departureTime
            if (scheduleChanged) {
                val st = legStates[idx] ?: continue
                st.observedDepartures.clear()
                st.plannedAtDeparture.clear()
                if (idx > activeLegIndex) {
                    st.reset()
                }
            }
        }
    }
}

internal fun parseIsoTimeMillis(time: String?): Long? {
    if (time.isNullOrBlank()) return null
    val trimmed = time.trim()
    return runCatching { OffsetDateTime.parse(trimmed).toInstant().toEpochMilli() }.getOrNull()
        ?: runCatching { ZonedDateTime.parse(trimmed).toInstant().toEpochMilli() }.getOrNull()
        ?: runCatching { Instant.parse(trimmed).toEpochMilli() }.getOrNull()
        ?: runCatching {
            LocalDateTime.parse(trimmed).atZone(ZoneId.systemDefault()).toInstant().toEpochMilli()
        }.getOrNull()
        ?: runCatching {
            LocalTime.parse(trimmed).atDate(LocalDate.now()).atZone(ZoneId.systemDefault()).toInstant().toEpochMilli()
        }.getOrNull()
}

private val ISO_FORMATTER: DateTimeFormatter = DateTimeFormatter.ISO_OFFSET_DATE_TIME

internal fun formatMillisLike(template: String?, millis: Long): String {
    if (!template.isNullOrBlank()) {
        val trimmed = template.trim()
        runCatching {
            val odt = OffsetDateTime.parse(trimmed)
            return Instant.ofEpochMilli(millis).atOffset(odt.offset).format(ISO_FORMATTER)
        }
        runCatching {
            val zdt = ZonedDateTime.parse(trimmed)
            return Instant.ofEpochMilli(millis).atZone(zdt.zone).format(ISO_FORMATTER)
        }
    }
    return Instant.ofEpochMilli(millis).atZone(ZoneId.systemDefault()).format(ISO_FORMATTER)
}

internal fun geoDistanceMeters(lat1: Double, lon1: Double, lat2: Double, lon2: Double): Float {
    val r = 6371000.0
    val dLat = (lat2 - lat1) * PI / 180.0
    val dLon = (lon2 - lon1) * PI / 180.0
    val rLat1 = lat1 * PI / 180.0
    val rLat2 = lat2 * PI / 180.0
    val a = sin(dLat / 2) * sin(dLat / 2) +
        cos(rLat1) * cos(rLat2) * sin(dLon / 2) * sin(dLon / 2)
    val c = 2.0 * asin(min(1.0, sqrt(a)))
    return (r * c).toFloat()
}

private data class SegProj(val t: Double, val distMeters: Float)

private fun projectPointToSegment(
    pLat: Double,
    pLon: Double,
    aLat: Double,
    aLon: Double,
    bLat: Double,
    bLon: Double
): SegProj {
    val refLat = (aLat + bLat) * 0.5
    val cosLat = cos(refLat * PI / 180.0)
    val mPerDeg = 111320.0
    val ax = (aLon - pLon) * cosLat * mPerDeg
    val ay = (aLat - pLat) * mPerDeg
    val bx = (bLon - pLon) * cosLat * mPerDeg
    val by = (bLat - pLat) * mPerDeg
    val vx = bx - ax
    val vy = by - ay
    val len2 = vx * vx + vy * vy
    val t = if (len2 > 1e-6) {
        (-(ax * vx + ay * vy) / len2).coerceIn(0.0, 1.0)
    } else {
        0.0
    }
    val dx = ax + t * vx
    val dy = ay + t * vy
    return SegProj(t = t, distMeters = hypot(dx, dy).toFloat())
}

internal fun buildLegStopNodes(leg: TripLeg): List<StopNode> {
    val list = mutableListOf<StopNode>()
    val dep0 = parseIsoTimeMillis(leg.departureTime)
    list.add(StopNode(leg.fromLat, leg.fromLon, arrMillis = dep0, depMillis = dep0))
    leg.intermediateStops.orEmpty().forEach { s ->
        val rawArr = s.arrivalTime.ifBlank { s.departureTime }
        val rawDep = s.departureTime.ifBlank { s.arrivalTime }
        list.add(StopNode(s.lat, s.lon, arrMillis = parseIsoTimeMillis(rawArr), depMillis = parseIsoTimeMillis(rawDep)))
    }
    val arrN = parseIsoTimeMillis(leg.arrivalTime)
    list.add(StopNode(leg.toLat, leg.toLon, arrMillis = arrN, depMillis = arrN))
    return list
}

internal fun legCorridorDistanceMeters(leg: TripLeg, lat: Double, lon: Double): Float? {
    var best: Float? = null
    fun consider(d: Float) {
        if (best == null || d < best!!) best = d
    }

    val nodes = buildLegStopNodes(leg)
    for (n in nodes) {
        if (n.lat != 0.0 || n.lon != 0.0) {
            consider(geoDistanceMeters(lat, lon, n.lat, n.lon))
        }
    }
    for (i in 0 until nodes.lastIndex) {
        val a = nodes[i]
        val b = nodes[i + 1]
        if ((a.lat != 0.0 || a.lon != 0.0) && (b.lat != 0.0 || b.lon != 0.0)) {
            consider(projectPointToSegment(lat, lon, a.lat, a.lon, b.lat, b.lon).distMeters)
        }
    }
    val coords = leg.coordinates
    if (coords != null && coords.size >= 2) {
        for (i in 0 until coords.lastIndex) {
            val a = coords[i]
            val b = coords[i + 1]
            if (a.size >= 2 && b.size >= 2) {
                consider(projectPointToSegment(lat, lon, a[0], a[1], b[0], b[1]).distMeters)
            }
        }
    }
    return best
}

private const val DEFAULT_ENTER_RADIUS_M = 55f
private const val DEFAULT_EXIT_RADIUS_M = 80f
private const val CORRIDOR_LOCK_RADIUS_M = 650f
private const val LIGHT_OFFSET_MIN_MS = 90_000L
private const val LIGHT_OFFSET_MAX_MS = 6 * 60_000L
private const val DEFAULT_GPS_FRESH_WINDOW_MS = 25_000L

private fun baseStopRadiiForRoute(routeType: RouteType?): Pair<Float, Float> = when (routeType) {
    RouteType.TRAIN -> 165f to 200f
    RouteType.METRO -> 110f to 140f
    RouteType.TRAM, RouteType.CABLE_TRAM, RouteType.AERIAL_LIFT, RouteType.FUNICULAR -> 70f to 95f
    RouteType.BUS, RouteType.FERRY, null -> DEFAULT_ENTER_RADIUS_M to DEFAULT_EXIT_RADIUS_M
}

private fun validStopDistance(a: StopNode?, b: StopNode?): Float? {
    if (a == null || b == null) return null
    if ((a.lat == 0.0 && a.lon == 0.0) || (b.lat == 0.0 && b.lon == 0.0)) return null
    val d = geoDistanceMeters(a.lat, a.lon, b.lat, b.lon)
    return d.takeIf { it > 1f }
}

private fun stopEnterRadiusMeters(nodes: List<StopNode>, idx: Int, baseEnter: Float): Float {
    val cur = nodes.getOrNull(idx) ?: return baseEnter
    val dPrev = validStopDistance(nodes.getOrNull(idx - 1), cur)
    val dNext = validStopDistance(cur, nodes.getOrNull(idx + 1))
    val minNeighbor = listOfNotNull(dPrev, dNext).minOrNull() ?: return baseEnter
    return min(baseEnter, max(20f, minNeighbor * 0.28f))
}

private fun stopExitRadiusMeters(
    nodes: List<StopNode>,
    idx: Int,
    baseExit: Float,
    enterRadiusAtIdx: Float
): Float {
    val cur = nodes.getOrNull(idx) ?: return baseExit
    val dNeighbor = validStopDistance(cur, nodes.getOrNull(idx + 1))
        ?: validStopDistance(nodes.getOrNull(idx - 1), cur)
        ?: return baseExit
    val capped = min(baseExit, max(28f, dNeighbor * 0.35f))
    val withHysteresis = max(capped, min(dNeighbor * 0.38f, enterRadiusAtIdx + 12f))
    return min(baseExit, withHysteresis)
}

private data class GpsStopMatch(
    val stopPosition: Int,
    val isAtStop: Boolean,
    val leftStartByGps: Boolean
)

private fun updateAndResolveTransitGps(
    leg: TripLeg,
    nodes: List<StopNode>,
    lat: Double,
    lon: Double,
    gpsFixMillis: Long,
    nowMillis: Long,
    state: LegGpsTrackState,
    gpsSpeedMps: Float? = null,
    gpsAccuracyM: Float? = null,
    motionAccelMillis: Long = 0L
): GpsStopMatch? {
    if (nodes.size < 2) return null

    val prevLat = state.lastFixLat
    val prevLon = state.lastFixLon
    if (prevLat == null || prevLon == null || geoDistanceMeters(lat, lon, prevLat, prevLon) >= 12f) {
        state.lastFixLat = lat
        state.lastFixLon = lon
        state.lastFixMovedMillis = nowMillis
    }

    val (baseEnter, baseExit) = baseStopRadiiForRoute(leg.route?.routeType)
    val enterRadii = FloatArray(nodes.size) { idx -> stopEnterRadiusMeters(nodes, idx, baseEnter) }
    val exitRadii = FloatArray(nodes.size) { idx -> stopExitRadiusMeters(nodes, idx, baseExit, enterRadii[idx]) }

    fun canAnchorAtStopWithSpeed(idx: Int, distMeters: Float): Boolean {
        if (gpsSpeedMps == null) return true
        if (idx == 0) return gpsSpeedMps <= 6.5f || distMeters <= 35f
        return gpsSpeedMps <= 4.5f || (distMeters <= 35f && gpsSpeedMps <= 7.0f)
    }

    fun anchorAtStop(idx: Int, dFromIdx: Float) {
        state.visitedStops.add(idx)
        state.lastAtStop = idx
        state.lastAtStopMillis = nowMillis
        state.dwellMinDistToPrev = dFromIdx
        val nextNode = nodes.getOrNull(idx + 1)?.takeIf { it.lat != 0.0 || it.lon != 0.0 }
        state.dwellRefDistToNext = nextNode?.let { geoDistanceMeters(lat, lon, it.lat, it.lon) }
        val initiallyStopped = idx == 0 || gpsSpeedMps == null || gpsSpeedMps <= 2.0f
        state.stoppedAtStopMillis = if (initiallyStopped) nowMillis else null
    }

    var minForwardStop = state.furthestStop
    state.visitedStops.forEach { v ->
        if (state.lastAtStop != v && v + 1 > minForwardStop) {
            minForwardStop = v + 1
        }
    }
    minForwardStop = minForwardStop.coerceIn(0, nodes.lastIndex)

    val prevAt = state.lastAtStop
    if (prevAt != null) {
        val prevNode = nodes[prevAt]
        val dFromPrev = geoDistanceMeters(lat, lon, prevNode.lat, prevNode.lon)
        val nextNode = nodes.getOrNull(prevAt + 1)?.takeIf { it.lat != 0.0 || it.lon != 0.0 }
        val dToNext = nextNode?.let { geoDistanceMeters(lat, lon, it.lat, it.lon) }

        val stoppedNow = (gpsSpeedMps != null && gpsSpeedMps <= 2.0f) ||
            (gpsSpeedMps == null && (nowMillis - state.lastAtStopMillis) >= 6_000L) ||
            (nowMillis - state.lastAtStopMillis) >= 10_000L
        if (state.stoppedAtStopMillis == null && stoppedNow) {
            state.stoppedAtStopMillis = nowMillis
            state.dwellMinDistToPrev = dFromPrev
            if (dToNext != null) {
                state.dwellRefDistToNext = dToNext
            }
        }

        val minPrev = state.dwellMinDistToPrev
        if (minPrev == null || dFromPrev <= minPrev + 5f) {
            if (minPrev == null || dFromPrev < minPrev) {
                state.dwellMinDistToPrev = dFromPrev
            }
            if (dToNext != null) {
                state.dwellRefDistToNext = dToNext
            }
        }

        val stoppedMs = state.stoppedAtStopMillis
        val settledAtStop = stoppedMs != null &&
            (prevAt == 0 || (nowMillis - state.lastAtStopMillis) >= 5_000L)
        val minAccelTime = if (stoppedMs != null) {
            if (prevAt == 0) state.lastAtStopMillis else stoppedMs + 1_500L
        } else {
            Long.MAX_VALUE
        }
        val recentAccel = motionAccelMillis > 0L &&
            motionAccelMillis >= minAccelTime &&
            (nowMillis - motionAccelMillis) in 0L..12_000L
        val reliableGps = gpsAccuracyM == null || gpsAccuracyM <= 65f
        val minMoveAway = when (leg.route?.routeType) {
            RouteType.BUS, RouteType.TRAM, RouteType.FERRY, null -> 25f
            else -> 35f
        }
        val movedAwayFromDwell = dFromPrev >= (state.dwellMinDistToPrev ?: dFromPrev) + minMoveAway
        val approachGain = if (dToNext != null && state.dwellRefDistToNext != null) {
            state.dwellRefDistToNext!! - dToNext
        } else {
            0f
        }
        val minVehicleSpeed = when (leg.route?.routeType) {
            RouteType.BUS, RouteType.FERRY, null -> 2.4f
            else -> 3.0f
        }
        val notStationaryBySpeed = gpsSpeedMps == null || gpsSpeedMps >= 1.8f
        val gpsApproachedNext = prevAt < nodes.lastIndex &&
            settledAtStop &&
            reliableGps &&
            notStationaryBySpeed &&
            movedAwayFromDwell &&
            (
                (gpsSpeedMps != null && gpsSpeedMps >= minVehicleSpeed && approachGain >= 20f) ||
                    (recentAccel && approachGain >= 30f) ||
                    (gpsSpeedMps == null && approachGain >= 70f)
                )

        val schedDep = prevNode.depMillis
        val isUndergroundLine = leg.route?.routeType == RouteType.METRO
        val nearOrAfterSchedDep = prevAt == 0 || schedDep == null || nowMillis >= schedDep - 4 * 60_000L
        val gpsPinnedOrStale = (gpsFixMillis > 0L && (nowMillis - gpsFixMillis) >= 6_000L) ||
            (gpsSpeedMps == null && state.lastFixMovedMillis > 0L && (nowMillis - state.lastFixMovedMillis) >= 6_000L)
        val accelPinnedDeparture = isUndergroundLine &&
            prevAt < nodes.lastIndex &&
            settledAtStop &&
            recentAccel &&
            nearOrAfterSchedDep &&
            gpsPinnedOrStale &&
            (nowMillis - state.lastAtStopMillis) >= 3_000L

        if (dFromPrev > exitRadii[prevAt] || gpsApproachedNext || accelPinnedDeparture) {
            if (prevAt !in state.observedDepartures && (nowMillis - state.lastAtStopMillis) <= 30 * 60_000L) {
                state.observedDepartures[prevAt] = nowMillis
                prevNode.depMillis?.let { state.plannedAtDeparture[prevAt] = it }
            }
            if (prevAt == 0) {
                state.hasLeftStart = true
            }
            if (prevAt + 1 > minForwardStop && prevAt < nodes.lastIndex) {
                minForwardStop = prevAt + 1
            }
            if (minForwardStop > state.furthestStop) {
                state.furthestStop = minForwardStop
            }
            state.lastAtStop = null
            state.stoppedAtStopMillis = null
            state.dwellMinDistToPrev = null
            state.dwellRefDistToNext = null
        } else {
            var nextEnterIdx = -1
            var nextEnterDist = Float.MAX_VALUE
            for (idx in (prevAt + 1)..nodes.lastIndex) {
                val n = nodes[idx]
                if (n.lat != 0.0 || n.lon != 0.0) {
                    val d = geoDistanceMeters(lat, lon, n.lat, n.lon)
                    if (d <= enterRadii[idx] && canAnchorAtStopWithSpeed(idx, d) && d < nextEnterDist) {
                        nextEnterDist = d
                        nextEnterIdx = idx
                    }
                }
            }
            val anchorIdx = if (nextEnterIdx != -1 && nextEnterDist + 25f < dFromPrev) {
                anchorAtStop(nextEnterIdx, nextEnterDist)
                state.hasLeftStart = true
                nextEnterIdx
            } else {
                state.visitedStops.add(prevAt)
                prevAt
            }
            if (anchorIdx > state.furthestStop) {
                state.furthestStop = anchorIdx
            }
            return GpsStopMatch(
                stopPosition = anchorIdx,
                isAtStop = true,
                leftStartByGps = state.hasLeftStart
            )
        }
    }

    var closestIdx = -1
    var closestDist = Float.MAX_VALUE
    for (idx in minForwardStop..nodes.lastIndex) {
        val n = nodes[idx]
        if (n.lat != 0.0 || n.lon != 0.0) {
            val d = geoDistanceMeters(lat, lon, n.lat, n.lon)
            if (d < closestDist) {
                closestDist = d
                closestIdx = idx
            }
        }
    }

    if (closestIdx != -1 && closestDist <= enterRadii[closestIdx]) {
        if (canAnchorAtStopWithSpeed(closestIdx, closestDist)) {
            anchorAtStop(closestIdx, closestDist)
            if (closestIdx > 0) {
                state.hasLeftStart = true
            }
            if (closestIdx > state.furthestStop) {
                state.furthestStop = closestIdx
            }
            return GpsStopMatch(
                stopPosition = closestIdx,
                isAtStop = true,
                leftStartByGps = state.hasLeftStart
            )
        } else {
            if (closestIdx > 0) {
                state.hasLeftStart = true
            }
            if (closestIdx > state.furthestStop) {
                state.furthestStop = closestIdx
            }
            return GpsStopMatch(
                stopPosition = closestIdx,
                isAtStop = false,
                leftStartByGps = state.hasLeftStart
            )
        }
    }

    val polyMatch = matchAlongPolyline(leg.coordinates, nodes, lat, lon)
    val segMatch = polyMatch ?: matchAlongStopSegments(nodes, lat, lon)
    if (segMatch == null || segMatch.second > CORRIDOR_LOCK_RADIUS_M) {
        return null
    }

    val segStartIdx = segMatch.first.coerceIn(0, nodes.lastIndex - 1)
    var nextStopPos = maxOf(minForwardStop, segStartIdx + 1).coerceIn(1, nodes.lastIndex)
    if (segStartIdx >= minForwardStop && segStartIdx !in state.visitedStops) {
        val segNode = nodes[segStartIdx]
        if (segNode.lat != 0.0 || segNode.lon != 0.0) {
            val dSegNode = geoDistanceMeters(lat, lon, segNode.lat, segNode.lon)
            if (dSegNode <= exitRadii[segStartIdx]) {
                nextStopPos = segStartIdx
            }
        }
    }
    val closestAnyDist = nodes.minOfOrNull { n ->
        if (n.lat != 0.0 || n.lon != 0.0) geoDistanceMeters(lat, lon, n.lat, n.lon) else Float.MAX_VALUE
    } ?: Float.MAX_VALUE
    if (segStartIdx > 0 || closestAnyDist > exitRadii[0] || nextStopPos > 1) {
        state.hasLeftStart = true
    }
    if (nextStopPos > state.furthestStop) {
        state.furthestStop = nextStopPos
    }

    return GpsStopMatch(
        stopPosition = nextStopPos,
        isAtStop = false,
        leftStartByGps = state.hasLeftStart
    )
}

private fun matchAlongPolyline(
    coords: List<List<Double>>?,
    nodes: List<StopNode>,
    lat: Double,
    lon: Double
): Pair<Int, Float>? {
    if (coords == null || coords.size < 2 || nodes.size < 2) return null

    val cumDist = DoubleArray(coords.size)
    for (i in 1 until coords.size) {
        val prev = coords[i - 1]
        val curr = coords[i]
        cumDist[i] = cumDist[i - 1] + geoDistanceMeters(prev[0], prev[1], curr[0], curr[1]).toDouble()
    }
    if (cumDist.last() < 20.0) return null

    fun projectOnPoly(pLat: Double, pLon: Double): Pair<Double, Float> {
        var bestD = Float.MAX_VALUE
        var bestS = 0.0
        for (i in 0 until coords.lastIndex) {
            val a = coords[i]
            val b = coords[i + 1]
            val proj = projectPointToSegment(pLat, pLon, a[0], a[1], b[0], b[1])
            if (proj.distMeters < bestD) {
                bestD = proj.distMeters
                bestS = cumDist[i] + proj.t * (cumDist[i + 1] - cumDist[i])
            }
        }
        return bestS to bestD
    }

    val (gpsS, gpsDist) = projectOnPoly(lat, lon)
    val stopS = DoubleArray(nodes.size)
    var lastS = 0.0
    for (k in nodes.indices) {
        val n = nodes[k]
        if (n.lat == 0.0 && n.lon == 0.0) {
            stopS[k] = lastS
            continue
        }
        val (s, _) = projectOnPoly(n.lat, n.lon)
        lastS = max(lastS, s)
        stopS[k] = lastS
    }

    for (k in 0 until nodes.lastIndex) {
        if (gpsS <= stopS[k + 1]) {
            return k to gpsDist
        }
    }
    return (nodes.lastIndex - 1) to gpsDist
}

private fun matchAlongStopSegments(
    nodes: List<StopNode>,
    lat: Double,
    lon: Double
): Pair<Int, Float>? {
    var bestSeg = -1
    var bestDist = Float.MAX_VALUE
    for (i in 0 until nodes.lastIndex) {
        val a = nodes[i]
        val b = nodes[i + 1]
        if ((a.lat == 0.0 && a.lon == 0.0) || (b.lat == 0.0 && b.lon == 0.0)) continue
        val proj = projectPointToSegment(lat, lon, a.lat, a.lon, b.lat, b.lon)
        if (proj.distMeters < bestDist) {
            bestDist = proj.distMeters
            bestSeg = i
        }
    }
    return if (bestSeg >= 0) bestSeg to bestDist else null
}

internal fun computeLegScheduleOffsets(
    nodes: List<StopNode>,
    state: LegGpsTrackState,
    routeType: RouteType? = null
): Map<Int, Long> {
    if (state.observedDepartures.isEmpty() || nodes.size < 2) return emptyMap()

    val latestDepStop = state.observedDepartures.keys.sortedDescending().firstOrNull { k ->
        (state.plannedAtDeparture[k] ?: nodes.getOrNull(k)?.depMillis) != null
    } ?: return emptyMap()

    val plannedDep = state.plannedAtDeparture[latestDepStop] ?: nodes[latestDepStop].depMillis ?: return emptyMap()
    val actualDep = state.observedDepartures[latestDepStop] ?: return emptyMap()
    val rawDelta = actualDep - plannedDep

    val minOffsetMs = if (routeType == RouteType.METRO) 30_000L else LIGHT_OFFSET_MIN_MS
    if (abs(rawDelta) < minOffsetMs || abs(rawDelta) > LIGHT_OFFSET_MAX_MS) {
        return emptyMap()
    }

    val offsets = mutableMapOf<Int, Long>()
    var prevAdjusted = actualDep
    for (j in (latestDepStop + 1) until nodes.size) {
        val rawOffset = if (routeType == RouteType.METRO) {
            rawDelta
        } else {
            val hop = (j - latestDepStop).coerceAtMost(5)
            val divisor = 1L shl hop
            rawDelta / divisor
        }
        val baseTime = nodes[j].arrMillis ?: nodes[j].depMillis
        if (baseTime != null) {
            var adjusted = baseTime + rawOffset
            if (adjusted < prevAdjusted + 20_000L) {
                adjusted = prevAdjusted + 20_000L
            }
            offsets[j] = adjusted - baseTime
            prevAdjusted = adjusted
        } else {
            offsets[j] = rawOffset
        }
    }
    return offsets
}

internal fun applyScheduleOffsetsToLeg(
    leg: TripLeg,
    offsets: Map<Int, Long>
): TripLeg {
    if (offsets.isEmpty() || leg.type != LegType.TRANSIT) return leg
    val inter = leg.intermediateStops.orEmpty()
    val lastIdx = inter.size + 1

    val newInter = inter.mapIndexed { idx, stop ->
        val stopPos = idx + 1
        val off = offsets[stopPos] ?: 0L
        if (off == 0L) {
            stop
        } else {
            val baseArr = parseIsoTimeMillis(stop.arrivalTime.ifBlank { stop.departureTime })
            val baseDep = parseIsoTimeMillis(stop.departureTime.ifBlank { stop.arrivalTime })
            val adjArr = baseArr?.let { formatMillisLike(stop.arrivalTime.ifBlank { stop.departureTime }, it + off) } ?: stop.arrivalTime
            val adjDep = baseDep?.let { formatMillisLike(stop.departureTime.ifBlank { stop.arrivalTime }, it + off) } ?: stop.departureTime
            val adjDelaySec = stop.delaySec + (off / 1000L).toInt()
            stop.copy(
                arrivalTime = adjArr,
                departureTime = adjDep,
                scheduledArrivalTime = stop.scheduledArrivalTime ?: stop.arrivalTime.takeIf { it.isNotBlank() },
                scheduledDepartureTime = stop.scheduledDepartureTime ?: stop.departureTime.takeIf { it.isNotBlank() },
                delaySec = adjDelaySec,
                isDelayed = stop.isDelayed || adjDelaySec >= 60
            )
        }
    }

    val endOff = offsets[lastIdx] ?: 0L
    val newArr = if (endOff != 0L) {
        parseIsoTimeMillis(leg.arrivalTime)?.let { formatMillisLike(leg.arrivalTime, it + endOff) } ?: leg.arrivalTime
    } else {
        leg.arrivalTime
    }
    val adjArrDelaySec = leg.arrivalDelaySec + (endOff / 1000L).toInt()

    return leg.copy(
        intermediateStops = newInter,
        arrivalTime = newArr,
        scheduledArrivalTime = if (endOff != 0L) (leg.scheduledArrivalTime ?: leg.arrivalTime) else leg.scheduledArrivalTime,
        arrivalDelaySec = adjArrDelaySec,
        isDelayed = leg.isDelayed || adjArrDelaySec >= 60
    )
}

private fun formatCountdown(targetMillis: Long?, nowMillis: Long): String? {
    if (targetMillis == null) return null
    val diffSec = ((targetMillis - nowMillis) / 1000L).toInt()
    return when {
        diffSec <= 0 -> null
        diffSec < 60 -> "Imminent"
        else -> "dans ${(diffSec + 30) / 60} min"
    }
}

fun resolveTrackedNavigationProgress(
    trip: ParsedTrip,
    location: Pair<Float, Float>?,
    gpsFixMillis: Long,
    nowMillis: Long,
    tracker: NavigationSessionTracker,
    exitSide: String? = null,
    platformRef: String? = null,
    platformHints: Map<Int, LegPlatformHint> = emptyMap(),
    gpsFreshWindowMs: Long = DEFAULT_GPS_FRESH_WINDOW_MS,
    gpsSpeedMps: Float? = null,
    gpsAccuracyM: Float? = null,
    motionAccelMillis: Long = 0L
): NavigationProgress {
    val legs = trip.legs
    val baseArrivalRaw = legs.lastOrNull()?.arrivalTime ?: trip.arrivalTime
    val baseArrivalMillis = parseIsoTimeMillis(baseArrivalRaw) ?: parseIsoTimeMillis(trip.arrivalTime)
    if (legs.isEmpty()) {
        val remMin = if (baseArrivalMillis != null) max(0, ((baseArrivalMillis - nowMillis) / 60_000L).toInt())
        else max(0, trip.durationSec / 60)
        return NavigationProgress(
            activeLegIndex = 0,
            activeStopPosition = null,
            isAtStop = false,
            isAlightingSoon = false,
            stopsRemaining = null,
            nextActionTitle = "Trajet",
            nextActionSubtitle = null,
            remainingMinutes = remMin,
            arrivalTimeText = formatTimeString(trip.arrivalTime),
            adjustedLegs = emptyList(),
            gpsSynced = location != null
        )
    }

    val freshLocation = if (location != null && (gpsFixMillis == 0L || (nowMillis - gpsFixMillis) <= gpsFreshWindowMs)) location else null
    val gpsIsFresh = freshLocation != null

    val timeLegIndex = legs.indexOfFirst { leg ->
        val arr = parseIsoTimeMillis(leg.arrivalTime)
        arr == null || arr > nowMillis
    }.let { idx -> if (idx == -1) legs.lastIndex else idx }

    var candidateIdx = maxOf(tracker.maxReachedLegIndex, timeLegIndex).coerceIn(0, legs.lastIndex)

    if (freshLocation != null) {
        val lat = freshLocation.first.toDouble()
        val lon = freshLocation.second.toDouble()

        var bestLegIdx = -1
        var bestLegDist = Float.MAX_VALUE
        legs.forEachIndexed { idx, leg ->
            val d = legCorridorDistanceMeters(leg, lat, lon) ?: return@forEachIndexed

            val effectiveD = if (leg.type == LegType.TRANSIT) d else d + 35f
            if (effectiveD < bestLegDist) {
                bestLegDist = effectiveD
                bestLegIdx = idx
            }
        }

        val currentDist = legCorridorDistanceMeters(legs[candidateIdx], lat, lon) ?: Float.MAX_VALUE

        if (bestLegIdx in 0 until candidateIdx &&
            bestLegDist <= 220f &&
            currentDist > 450f
        ) {
            for (resetIdx in (bestLegIdx + 1)..legs.lastIndex) {
                tracker.stateForLeg(resetIdx).reset()
            }
            candidateIdx = bestLegIdx
            tracker.maxReachedLegIndex = bestLegIdx
        } else {

            for (idx in (candidateIdx + 1)..legs.lastIndex) {
                val leg = legs[idx]
                if (leg.type != LegType.TRANSIT) continue
                val dep = parseIsoTimeMillis(leg.departureTime)
                val d = legCorridorDistanceMeters(leg, lat, lon)
                val nodesForLeg = buildLegStopNodes(leg)
                val enterRadius = baseStopRadiiForRoute(leg.route?.routeType).first
                val atLaterStop = nodesForLeg.drop(1).any { n ->
                    (n.lat != 0.0 || n.lon != 0.0) &&
                        geoDistanceMeters(lat, lon, n.lat, n.lon) <= enterRadius
                }
                val curLegType = legs[candidateIdx].type
                val fastOnCorridor = gpsSpeedMps != null && gpsSpeedMps >= 4.0f && d != null && d <= 180f &&
                    (curLegType == LegType.WALK || curLegType == LegType.TRANSFERT)
                if (dep != null && nowMillis < dep - 180_000L && !atLaterStop && !fastOnCorridor) continue
                if (d != null && d <= 220f) {
                    candidateIdx = idx
                }
            }
        }
    }

    while (candidateIdx < legs.lastIndex &&
        (legs[candidateIdx].type == LegType.WALK || legs[candidateIdx].type == LegType.TRANSFERT)
    ) {
        val cur = legs[candidateIdx]
        val next = legs[candidateIdx + 1]
        val curArr = parseIsoTimeMillis(cur.arrivalTime)
        val nextDep = parseIsoTimeMillis(next.departureTime)
        val arriveThreshold = when {
            cur.type == LegType.TRANSFERT -> 45f
            next.route?.routeType == RouteType.TRAIN -> 165f
            else -> 120f
        }
        val atStationByGps = if (freshLocation != null && (next.fromLat != 0.0 || next.fromLon != 0.0)) {
            geoDistanceMeters(freshLocation.first.toDouble(), freshLocation.second.toDouble(), next.fromLat, next.fromLon) <= arriveThreshold
        } else false

        val shouldAdvance = if (freshLocation != null && next.type == LegType.TRANSIT) {
            if (cur.type == LegType.TRANSFERT) {
                (atStationByGps && (curArr == null || nowMillis >= curArr - 30_000L)) ||
                    (nextDep != null && nowMillis >= nextDep - 30_000L)
            } else {
                atStationByGps ||
                    (curArr != null && nowMillis >= curArr + 120_000L && (legCorridorDistanceMeters(cur, freshLocation.first.toDouble(), freshLocation.second.toDouble()) ?: Float.MAX_VALUE) > 250f)
            }
        } else {
            (curArr != null && nowMillis >= curArr) || (nextDep != null && nowMillis >= nextDep - 60_000L)
        }
        if (shouldAdvance) {
            candidateIdx++
        } else {
            break
        }
    }

    val activeLegIndex = candidateIdx
    if (activeLegIndex > tracker.maxReachedLegIndex) {
        tracker.maxReachedLegIndex = activeLegIndex
    }

    val baseActiveLeg = legs[activeLegIndex]
    val nodes = buildLegStopNodes(baseActiveLeg)
    val legState = tracker.stateForLeg(activeLegIndex)
    val preOffsets = if (baseActiveLeg.type == LegType.TRANSIT) {
        computeLegScheduleOffsets(nodes, legState, baseActiveLeg.route?.routeType)
    } else emptyMap()

    val activeAnchorStop = legState.lastAtStop
    val anchorDepMillis = activeAnchorStop?.let { idx ->
        nodes.getOrNull(idx)?.depMillis?.let { it + (preOffsets[idx] ?: 0L) }
    }
    val staleAtPunctualDeparture = baseActiveLeg.type == LegType.TRANSIT &&
        baseActiveLeg.route?.routeType == RouteType.METRO &&
        activeAnchorStop != null &&
        activeAnchorStop < nodes.lastIndex &&
        anchorDepMillis != null &&
        nowMillis >= anchorDepMillis + 8_000L &&
        gpsFixMillis > 0L &&
        (nowMillis - gpsFixMillis) >= 10_000L

    if (staleAtPunctualDeparture) {
        legState.visitedStops.add(activeAnchorStop)
        if (activeAnchorStop == 0) {
            legState.hasLeftStart = true
        }
        if (activeAnchorStop + 1 > legState.furthestStop) {
            legState.furthestStop = activeAnchorStop + 1
        }
        legState.lastAtStop = null
        legState.stoppedAtStopMillis = null
        legState.dwellMinDistToPrev = null
        legState.dwellRefDistToNext = null
    } else if (baseActiveLeg.type == LegType.TRANSIT &&
        freshLocation == null &&
        baseActiveLeg.route?.routeType == RouteType.METRO &&
        legState.lastAtStop == 0 &&
        !legState.hasLeftStart &&
        nodes.size >= 2 &&
        motionAccelMillis >= legState.lastAtStopMillis + 3_000L &&
        (nowMillis - motionAccelMillis) in 0L..12_000L
    ) {
        if (0 !in legState.observedDepartures) {
            legState.observedDepartures[0] = motionAccelMillis
            nodes.getOrNull(0)?.depMillis?.let { legState.plannedAtDeparture[0] = it }
        }
        legState.visitedStops.add(0)
        legState.hasLeftStart = true
        if (legState.furthestStop < 1) {
            legState.furthestStop = 1
        }
        legState.lastAtStop = null
        legState.stoppedAtStopMillis = null
        legState.dwellMinDistToPrev = null
        legState.dwellRefDistToNext = null
    }

    val gpsMatch = if (baseActiveLeg.type == LegType.TRANSIT && freshLocation != null && !staleAtPunctualDeparture) {
        updateAndResolveTransitGps(
            leg = baseActiveLeg,
            nodes = nodes,
            lat = freshLocation.first.toDouble(),
            lon = freshLocation.second.toDouble(),
            gpsFixMillis = gpsFixMillis,
            nowMillis = nowMillis,
            state = legState,
            gpsSpeedMps = gpsSpeedMps,
            gpsAccuracyM = gpsAccuracyM,
            motionAccelMillis = motionAccelMillis
        )
    } else null

    val stopOffsets = if (baseActiveLeg.type == LegType.TRANSIT) {
        computeLegScheduleOffsets(nodes, legState, baseActiveLeg.route?.routeType)
    } else emptyMap()

    val adjustedLegs = legs.mapIndexed { idx, leg ->
        if (idx == activeLegIndex && stopOffsets.isNotEmpty()) {
            applyScheduleOffsetsToLeg(leg, stopOffsets)
        } else {
            leg
        }
    }
    val activeLeg = adjustedLegs[activeLegIndex]
    val adjustedNodes = buildLegStopNodes(activeLeg)

    val depMillis = adjustedNodes.firstOrNull()?.depMillis
    val arrMillis = adjustedNodes.lastOrNull()?.arrMillis

    val (activeStopPosition, isAtStop) = if (activeLeg.type == LegType.TRANSIT) {
        if (gpsMatch != null) {
            gpsMatch.stopPosition to gpsMatch.isAtStop
        } else {

            when {
                depMillis != null && nowMillis < depMillis && !legState.hasLeftStart && legState.furthestStop == 0 -> 0 to true
                arrMillis != null && nowMillis >= arrMillis -> adjustedNodes.lastIndex to true
                else -> {
                    val intermediateCount = activeLeg.intermediateStops.orEmpty().size
                    val nextIdx = (1..intermediateCount).firstOrNull { pos ->
                        val node = adjustedNodes[pos]
                        val t = node.depMillis ?: node.arrMillis
                        t == null || t > nowMillis
                    }
                    if (nextIdx == null) {
                        adjustedNodes.lastIndex to false
                    } else {
                        val clampedIdx = maxOf(nextIdx, legState.furthestStop).coerceIn(0, adjustedNodes.lastIndex)
                        val node = adjustedNodes[clampedIdx]
                        val dwelling = legState.lastAtStop == clampedIdx || (
                            node.arrMillis != null && node.depMillis != null &&
                                nowMillis >= node.arrMillis && nowMillis <= node.depMillis
                            )
                        clampedIdx to dwelling
                    }
                }
            }
        }
    } else {
        null to false
    }

    val stopsRemaining: Int? = if (activeLeg.type == LegType.TRANSIT) {
        val pos = activeStopPosition ?: 0
        max(1, adjustedNodes.lastIndex - pos)
    } else null

    val notBoardedYet = if (activeLeg.type == LegType.TRANSIT) {
        when {
            gpsMatch != null -> gpsMatch.stopPosition == 0 && gpsMatch.isAtStop && !gpsMatch.leftStartByGps
            gpsIsFresh && !legState.hasLeftStart && legState.furthestStop == 0 -> true
            else -> depMillis != null && nowMillis < depMillis
        }
    } else false

    val isAlightingSoon = activeLeg.type == LegType.TRANSIT &&
        !notBoardedYet &&
        stopsRemaining != null && stopsRemaining in 1..2

    val lastStopOffset = stopOffsets[adjustedNodes.lastIndex] ?: 0L
    val adjustedTripArrivalMillis = baseArrivalMillis?.let {
        if (activeLegIndex == legs.lastIndex || (activeLegIndex == legs.lastIndex - 1 && legs.last().type == LegType.WALK)) {
            it + lastStopOffset
        } else {
            it
        }
    }
    val arrivalTimeText = adjustedTripArrivalMillis?.let {
        formatTimeString(formatMillisLike(trip.arrivalTime, it))
    } ?: formatTimeString(trip.arrivalTime)

    val remainingMinutes = if (adjustedTripArrivalMillis != null) {
        max(0, ((adjustedTripArrivalMillis - nowMillis) / 60_000L).toInt())
    } else {
        max(0, trip.durationSec / 60)
    }

    val countdown = formatCountdown(depMillis, nowMillis)
    val targetTransitIdx = if (activeLeg.type == LegType.TRANSIT) {
        activeLegIndex
    } else {
        val rel = adjustedLegs.drop(activeLegIndex + 1).indexOfFirst { it.type == LegType.TRANSIT }
        if (rel >= 0) activeLegIndex + 1 + rel else -1
    }
    val hint = if (targetTransitIdx >= 0) platformHints[targetTransitIdx] else null
    val resolvedExitSide = hint?.exitSide?.takeIf { it == "left" || it == "right" } ?: exitSide
    val resolvedPlatformRef = hint?.ref?.takeIf { it.isNotBlank() } ?: platformRef

    val (title, subtitle) = when (activeLeg.type) {
        LegType.WALK -> {
            val nextTransit = adjustedLegs.drop(activeLegIndex + 1).firstOrNull { it.type == LegType.TRANSIT }
            val destLabel = activeLeg.toStopName.takeIf { it.isNotBlank() }
                ?: nextTransit?.fromStopName?.takeIf { it.isNotBlank() }
            val t = if (destLabel != null) {
                "Marchez ${distanceToString(activeLeg.distanceKm)} vers $destLabel"
            } else {
                "Marchez ${distanceToString(activeLeg.distanceKm)} jusqu'à destination"
            }
            val sub = if (nextTransit != null) {
                val depStr = formatTimeString(nextTransit.departureTime)
                val platform = nextTransit.departurePlatform?.takeIf { it.isNotBlank() }?.let { "Quai $it" }
                val line = nextTransit.route?.shortName?.let { "Ligne $it " } ?: ""
                val arrPlatform = (resolvedPlatformRef ?: nextTransit.arrivalPlatform)?.takeIf { it.isNotBlank() }?.let { "Arrivée Quai $it" }
                val exit = when (resolvedExitSide) {
                    "left" -> "Sortie à gauche"
                    "right" -> "Sortie à droite"
                    else -> null
                }
                listOfNotNull(platform, "${line}à $depStr", arrPlatform, exit).joinToString(" • ")
            } else {
                "Arrivée prévue à $arrivalTimeText"
            }
            t to sub
        }

        LegType.BIKE -> {
            "Pédalez ${distanceToString(activeLeg.distanceKm)} vers ${activeLeg.toStopName}" to
                "Arrivée à ${formatTimeString(activeLeg.arrivalTime)}"
        }

        LegType.TRANSFERT -> {
            val nextTransit = adjustedLegs.drop(activeLegIndex + 1).firstOrNull { it.type == LegType.TRANSIT }
            val t = "Correspondance à ${activeLeg.fromStopName}"
            val sub = if (nextTransit != null) {
                val platform = nextTransit.departurePlatform?.takeIf { it.isNotBlank() }?.let { "Quai $it • " } ?: ""
                val line = nextTransit.route?.shortName?.let { "$it " } ?: ""
                val nextCountdown = formatCountdown(parseIsoTimeMillis(nextTransit.departureTime), nowMillis)
                val arrPlatform = (resolvedPlatformRef ?: nextTransit.arrivalPlatform)?.takeIf { it.isNotBlank() }?.let { "Arrivée Quai $it" }
                listOfNotNull(
                    "${platform}${line}vers ${nextTransit.headsign ?: nextTransit.toStopName}",
                    nextCountdown,
                    arrPlatform
                ).joinToString(" • ")
            } else null
            t to sub
        }

        LegType.TRANSIT -> {
            val lineName = activeLeg.route?.shortName?.takeIf { it.isNotBlank() } ?: "Transport"
            if (notBoardedYet) {
                val depPlatform = activeLeg.departurePlatform?.takeIf { it.isNotBlank() }?.let { "Quai $it" }
                val arrPlatform = (resolvedPlatformRef ?: activeLeg.arrivalPlatform)?.takeIf { it.isNotBlank() }?.let { "Arrivée Quai $it" }
                val exit = when (resolvedExitSide) {
                    "left" -> "Sortie à gauche"
                    "right" -> "Sortie à droite"
                    else -> null
                }
                val trainSize = activeLeg.isLongTrain?.let { if (it) "Train long" else "Train court" }
                val t = "Prenez $lineName vers ${activeLeg.headsign ?: activeLeg.toStopName}"
                val sub = listOfNotNull(
                    countdown ?: "Départ à ${formatTimeString(activeLeg.departureTime)}",
                    depPlatform,
                    trainSize,
                    arrPlatform,
                    exit
                ).joinToString(" • ")
                t to sub
            } else {
                val stopWord = if ((stopsRemaining ?: 1) <= 1) "arrêt" else "arrêts"
                val t = "$lineName • Descendez à ${activeLeg.toStopName}"
                val sub = buildString {
                    append("Dans ${stopsRemaining ?: 1} $stopWord")
                    val arr = formatTimeString(activeLeg.arrivalTime)
                    if (arr.isNotBlank()) append(" • Arrivée $arr")
                    val quai = (resolvedPlatformRef ?: activeLeg.arrivalPlatform)?.takeIf { it.isNotBlank() }
                    if (quai != null) append(" • Quai $quai")
                    when (resolvedExitSide) {
                        "left" -> append(" • Sortie à gauche")
                        "right" -> append(" • Sortie à droite")
                    }
                }
                t to sub
            }
        }
    }

    return NavigationProgress(
        activeLegIndex = activeLegIndex,
        activeStopPosition = activeStopPosition,
        isAtStop = isAtStop,
        isAlightingSoon = isAlightingSoon,
        stopsRemaining = stopsRemaining,
        nextActionTitle = title,
        nextActionSubtitle = subtitle,
        remainingMinutes = remainingMinutes,
        arrivalTimeText = arrivalTimeText,
        adjustedLegs = adjustedLegs,
        gpsSynced = gpsIsFresh,
        hasBoarded = activeLeg.type == LegType.TRANSIT && !notBoardedYet
    )
}

data class RecalcTriggerDecision(
    val shouldRecalc: Boolean,
    val forceSnapToNow: Boolean = false
)

internal fun detectRecalculationTrigger(
    trip: ParsedTrip,
    progress: NavigationProgress,
    tracker: NavigationSessionTracker,
    nowMillis: Long,
    location: Pair<Float, Float>?,
    gpsSpeedMps: Float?
): RecalcTriggerDecision {
    val activeIdx = progress.activeLegIndex
    val leg = trip.legs.getOrNull(activeIdx) ?: return RecalcTriggerDecision(false)

    return when (leg.type) {
        LegType.WALK, LegType.BIKE -> {
            val hasNextTransit = trip.legs.drop(activeIdx + 1).any { it.type == LegType.TRANSIT }
            if (!hasNextTransit) return RecalcTriggerDecision(false)
            if (gpsSpeedMps != null && gpsSpeedMps >= 4.0f) {
                return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = true)
            }
            if (location != null && (leg.toLat != 0.0 || leg.toLon != 0.0)) {
                val distKm = geoDistanceMeters(
                    location.first.toDouble(),
                    location.second.toDouble(),
                    leg.toLat,
                    leg.toLon
                ) / 1000.0
                val speedKmh = if (leg.type == LegType.BIKE) 15.0 else 4.8
                val estWalkMs = ((distKm / speedKmh) * 3600_000.0).toLong()
                val plannedArrMs = parseIsoTimeMillis(leg.arrivalTime)
                if (plannedArrMs != null && abs((nowMillis + estWalkMs) - plannedArrMs) >= 60_000L) {
                    return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = false)
                }
            }
            RecalcTriggerDecision(false)
        }

        LegType.TRANSFERT -> {
            val nextTransit = trip.legs.getOrNull(activeIdx + 1)
            val nextDepMs = parseIsoTimeMillis(nextTransit?.departureTime)
            if (progress.isAtStop && nextDepMs != null && nowMillis < nextDepMs - 60_000L) {
                return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = true)
            }
            if (nextDepMs != null && nowMillis > nextDepMs + 45_000L) {
                return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = false)
            }
            RecalcTriggerDecision(false)
        }

        LegType.TRANSIT -> {
            val depMs = parseIsoTimeMillis(leg.departureTime)
            val arrMs = parseIsoTimeMillis(leg.arrivalTime)
            val legState = tracker.stateForLeg(activeIdx)

            if (!progress.hasBoarded) {
                if (progress.isAtStop && depMs != null && nowMillis < depMs - 45_000L) {
                    return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = true)
                }
                if (depMs != null && nowMillis > depMs + 45_000L) {
                    return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = false)
                }
            } else {
                val obsStop = legState.observedDepartures.keys.maxOrNull()
                if (obsStop != null) {
                    val obsMs = legState.observedDepartures[obsStop]
                    val plannedMs = buildLegStopNodes(leg).getOrNull(obsStop)?.depMillis
                    if (obsMs != null && plannedMs != null && abs(obsMs - plannedMs) >= 45_000L) {
                        return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = false)
                    }
                }
                val stopPos = progress.activeStopPosition
                if (stopPos != null && stopPos >= 1) {
                    val nodes = buildLegStopNodes(leg)
                    val targetNodeTime = nodes.getOrNull(stopPos)?.let { it.arrMillis ?: it.depMillis }
                    val prevNodeTime = nodes.getOrNull(stopPos - 1)?.let { it.depMillis ?: it.arrMillis }
                    if (progress.isAtStop && targetNodeTime != null && abs(nowMillis - targetNodeTime) >= 60_000L) {
                        return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = false)
                    }
                    if (!progress.isAtStop && targetNodeTime != null && nowMillis > targetNodeTime + 60_000L) {
                        return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = false)
                    }
                    if (!progress.isAtStop && prevNodeTime != null && nowMillis < prevNodeTime - 60_000L) {
                        return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = false)
                    }
                }
                if (arrMs != null && nowMillis > arrMs + 45_000L) {
                    return RecalcTriggerDecision(shouldRecalc = true, forceSnapToNow = false)
                }
            }
            RecalcTriggerDecision(false)
        }
    }
}
