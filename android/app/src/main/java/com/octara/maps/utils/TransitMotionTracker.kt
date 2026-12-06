package com.octara.maps.utils

import android.content.Context
import android.hardware.Sensor
import android.hardware.SensorEvent
import android.hardware.SensorEventListener
import android.hardware.SensorManager
import com.octara.maps.types.RouteType
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlin.math.sqrt

data class TransitMotionState(
    val lastDepartureAccelMillis: Long = 0L,
    val smoothedAccelMps2: Float = 0f,
    val lastStepMillis: Long = 0L,
    val isTracking: Boolean = false
)

class DepartureMotionDetector(
    private var routeType: RouteType? = null
) {
    private var emaAx = 0f
    private var emaAy = 0f
    private var emaAz = 0f
    private var lastSampleMillis = 0L
    private var sustainedStartMillis = 0L
    private var lastStepMillis = 0L
    private var lastTriggeredMillis = 0L
    private var warmupStartMillis = 0L

    fun setRouteType(type: RouteType?) {
        if (routeType != type) {
            routeType = type
            sustainedStartMillis = 0L
        }
    }

    fun reset() {
        emaAx = 0f
        emaAy = 0f
        emaAz = 0f
        lastSampleMillis = 0L
        sustainedStartMillis = 0L
        lastStepMillis = 0L
        lastTriggeredMillis = 0L
        warmupStartMillis = 0L
    }

    fun onStep(nowMillis: Long) {
        lastStepMillis = nowMillis
        sustainedStartMillis = 0L
    }

    fun onLinearAcceleration(
        ax: Float,
        ay: Float,
        az: Float,
        nowMillis: Long,
        warmupMs: Long = 0L
    ): Pair<Float, Boolean> {
        if (warmupStartMillis == 0L) {
            warmupStartMillis = nowMillis
        }
        if (warmupMs > 0L && (nowMillis - warmupStartMillis) < warmupMs) {
            lastSampleMillis = nowMillis
            return 0f to false
        }

        val dtMs = if (lastSampleMillis > 0L && nowMillis > lastSampleMillis) {
            (nowMillis - lastSampleMillis).coerceAtMost(500L)
        } else {
            50L
        }
        lastSampleMillis = nowMillis

        val dtSec = dtMs / 1000f
        val alpha = dtSec / (0.6f + dtSec)
        emaAx += alpha * (ax - emaAx)
        emaAy += alpha * (ay - emaAy)
        emaAz += alpha * (az - emaAz)

        val smoothedMag = sqrt(emaAx * emaAx + emaAy * emaAy + emaAz * emaAz)

        if (lastStepMillis > 0L && (nowMillis - lastStepMillis) < STEP_SUPPRESSION_MS) {
            sustainedStartMillis = 0L
            return smoothedMag to false
        }

        val (minAccelMps2, minDurationMs) = thresholdsForRoute(routeType)
        if (smoothedMag >= minAccelMps2) {
            if (sustainedStartMillis == 0L) {
                sustainedStartMillis = nowMillis
            } else if ((nowMillis - sustainedStartMillis) >= minDurationMs &&
                (nowMillis - lastTriggeredMillis) >= TRIGGER_COOLDOWN_MS
            ) {
                lastTriggeredMillis = nowMillis
                return smoothedMag to true
            }
        } else if (smoothedMag < minAccelMps2 * 0.65f) {
            sustainedStartMillis = 0L
        }

        return smoothedMag to false
    }

    companion object {
        private const val STEP_SUPPRESSION_MS = 2_500L
        private const val TRIGGER_COOLDOWN_MS = 5_000L

        internal fun thresholdsForRoute(routeType: RouteType?): Pair<Float, Long> = when (routeType) {
            RouteType.TRAIN -> 0.45f to 2_200L
            RouteType.METRO -> 0.68f to 2_200L
            RouteType.TRAM, RouteType.CABLE_TRAM, RouteType.AERIAL_LIFT, RouteType.FUNICULAR -> 0.55f to 1_900L
            RouteType.BUS, RouteType.FERRY, null -> 0.60f to 1_700L
        }
    }
}

object TransitMotionTracker : SensorEventListener {
    private val _state = MutableStateFlow(TransitMotionState())
    val state: StateFlow<TransitMotionState> = _state.asStateFlow()

    private val detector = DepartureMotionDetector()
    private var sensorManager: SensorManager? = null
    private var usingLinearAccel = false

    private val gravity = FloatArray(3)
    private var gravityInitialized = false

    fun start(context: Context, routeType: RouteType? = null) {
        detector.setRouteType(routeType)
        if (_state.value.isTracking) return

        val sm = context.applicationContext.getSystemService(Context.SENSOR_SERVICE) as? SensorManager
            ?: return
        sensorManager = sm
        detector.reset()
        detector.setRouteType(routeType)
        gravityInitialized = false

        val linearAccel = sm.getDefaultSensor(Sensor.TYPE_LINEAR_ACCELERATION)
        if (linearAccel != null) {
            usingLinearAccel = true
            sm.registerListener(this, linearAccel, SensorManager.SENSOR_DELAY_GAME)
        } else {
            usingLinearAccel = false
            sm.getDefaultSensor(Sensor.TYPE_ACCELEROMETER)?.let { accel ->
                sm.registerListener(this, accel, SensorManager.SENSOR_DELAY_GAME)
            }
        }

        sm.getDefaultSensor(Sensor.TYPE_STEP_DETECTOR)?.let { step ->
            sm.registerListener(this, step, SensorManager.SENSOR_DELAY_UI)
        }

        _state.value = TransitMotionState(isTracking = true)
    }

    fun updateRouteType(routeType: RouteType?) {
        detector.setRouteType(routeType)
    }

    fun stop() {
        sensorManager?.unregisterListener(this)
        sensorManager = null
        detector.reset()
        gravityInitialized = false
        _state.value = TransitMotionState(isTracking = false)
    }

    override fun onSensorChanged(event: SensorEvent) {
        val now = System.currentTimeMillis()
        when (event.sensor.type) {
            Sensor.TYPE_STEP_DETECTOR -> {
                detector.onStep(now)
                _state.value = _state.value.copy(lastStepMillis = now)
            }

            Sensor.TYPE_LINEAR_ACCELERATION -> {
                val (mag, triggered) = detector.onLinearAcceleration(
                    event.values[0],
                    event.values[1],
                    event.values[2],
                    now
                )
                _state.value = _state.value.copy(
                    smoothedAccelMps2 = mag,
                    lastDepartureAccelMillis = if (triggered) now else _state.value.lastDepartureAccelMillis
                )
            }

            Sensor.TYPE_ACCELEROMETER -> {
                if (usingLinearAccel) return
                val x = event.values[0]
                val y = event.values[1]
                val z = event.values[2]
                if (!gravityInitialized) {
                    gravity[0] = x
                    gravity[1] = y
                    gravity[2] = z
                    gravityInitialized = true
                    return
                }
                val gAlpha = 0.9f
                gravity[0] = gAlpha * gravity[0] + (1f - gAlpha) * x
                gravity[1] = gAlpha * gravity[1] + (1f - gAlpha) * y
                gravity[2] = gAlpha * gravity[2] + (1f - gAlpha) * z
                val (mag, triggered) = detector.onLinearAcceleration(
                    x - gravity[0],
                    y - gravity[1],
                    z - gravity[2],
                    now,
                    warmupMs = 1_200L
                )
                _state.value = _state.value.copy(
                    smoothedAccelMps2 = mag,
                    lastDepartureAccelMillis = if (triggered) now else _state.value.lastDepartureAccelMillis
                )
            }
        }
    }

    override fun onAccuracyChanged(sensor: Sensor?, accuracy: Int) {}
}
