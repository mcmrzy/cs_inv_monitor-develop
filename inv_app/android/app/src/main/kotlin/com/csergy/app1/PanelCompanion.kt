package com.csergy.app1

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.bluetooth.BluetoothAdapter
import android.bluetooth.BluetoothDevice
import android.bluetooth.BluetoothGatt
import android.bluetooth.BluetoothGattCallback
import android.bluetooth.BluetoothGattCharacteristic
import android.bluetooth.BluetoothManager
import android.bluetooth.BluetoothProfile
import android.bluetooth.le.ScanFilter
import android.companion.AssociationInfo
import android.companion.AssociationRequest
import android.companion.BluetoothDeviceFilter
import android.companion.BluetoothLeDeviceFilter
import android.companion.CompanionDeviceManager
import android.companion.CompanionDeviceService
import android.content.Context
import android.content.IntentSender
import android.content.pm.PackageManager
import android.os.Build
import android.os.Handler
import android.os.Looper
import io.flutter.plugin.common.BinaryMessenger
import io.flutter.plugin.common.MethodChannel
import java.util.Locale
import java.util.UUID

@Suppress("DEPRECATION")
@SuppressLint("MissingPermission")
internal class PanelCompanionChannel(
    private val activity: MainActivity,
    messenger: BinaryMessenger,
) {
    private val channel = MethodChannel(messenger, "com.csergy.app1/panel_companion")
    private val manager = activity.getSystemService(CompanionDeviceManager::class.java)
    private var pending: Pending? = null

    private data class Pending(val address: String, val result: MethodChannel.Result)

    init {
        channel.setMethodCallHandler { call, result ->
            val supported = Build.VERSION.SDK_INT >= 31 &&
                activity.packageManager.hasSystemFeature(PackageManager.FEATURE_COMPANION_DEVICE_SETUP)
            if (!supported || manager == null) {
                result.success(false)
                return@setMethodCallHandler
            }
            try {
                when (call.method) {
                    "setEnabled" -> {
                        val enabled = call.argument<Boolean>("enabled") == true
                        panelCompanionPreferences(activity).edit().putBoolean("enabled", enabled).apply()
                        PanelCompanionService.updateConnectionPolicy()
                        result.success(true)
                    }
                    "enroll" -> enroll(requireAddress(call.argument<String>("address")), result)
                    "forget" -> {
                        val address = requireAddress(call.argument<String>("address"))
                        remember(address, false)
                        result.success(true)
                    }
                    else -> result.notImplemented()
                }
            } catch (e: RuntimeException) {
                if (pending?.result === result) pending = null
                result.error("PANEL_COMPANION", e.message, null)
            }
        }
    }

    private fun requireAddress(value: String?): String {
        require(value != null && BluetoothAdapter.checkBluetoothAddress(value))
        return value
    }

    private fun enroll(address: String, result: MethodChannel.Result) {
        val adapter = activity.getSystemService(BluetoothManager::class.java)?.adapter
        if (activity.checkSelfPermission(Manifest.permission.BLUETOOTH_CONNECT) !=
            PackageManager.PERMISSION_GRANTED ||
            adapter?.bondedDevices?.any { it.address == address } != true ||
            !panelCompanionPreferences(activity).getBoolean("enabled", false)
        ) {
            result.success(false)
            return
        }
        val companion = checkNotNull(manager)
        if (companion.associations.any { it.equals(address, ignoreCase = true) }) {
            remember(address, true)
            result.success(true)
            return
        }
        if (pending != null) {
            result.success(false)
            return
        }

        // The first filter includes bonded devices even while the panel is connected.
        val request = AssociationRequest.Builder()
            .addDeviceFilter(BluetoothDeviceFilter.Builder().setAddress(address).build())
            .addDeviceFilter(
                BluetoothLeDeviceFilter.Builder()
                    .setScanFilter(ScanFilter.Builder().setDeviceAddress(address).build())
                    .build(),
            )
            .setSingleDevice(true)
            .build()
        val enrollment = Pending(address, result)
        pending = enrollment
        companion.associate(request, object : CompanionDeviceManager.Callback() {
            override fun onDeviceFound(sender: IntentSender) = launch(sender)
            override fun onAssociationPending(sender: IntentSender) = launch(sender)

            private fun launch(sender: IntentSender) {
                if (pending !== enrollment) return
                try {
                    activity.startIntentSenderForResult(sender, REQUEST, null, 0, 0, 0)
                } catch (_: IntentSender.SendIntentException) {
                    complete(false)
                }
            }

            override fun onFailure(error: CharSequence?) {
                if (pending === enrollment) complete(false)
            }
        }, Handler(Looper.getMainLooper()))
    }

    fun onActivityResult(request: Int, result: Int): Boolean {
        if (request != REQUEST) return false
        val entry = pending ?: return true
        if (result == Activity.RESULT_OK) {
            try {
                remember(entry.address, true)
                complete(true)
            } catch (_: RuntimeException) {
                complete(false)
            }
        } else {
            complete(false)
        }
        return true
    }

    private fun remember(address: String, observe: Boolean) {
        val companion = checkNotNull(manager)
        val settings = panelCompanionPreferences(activity)
        val addresses = settings.getStringSet("addresses", emptySet()).orEmpty().toMutableSet()
        if (observe) {
            companion.startObservingDevicePresence(address)
            addresses.add(address)
        } else {
            if (addresses.remove(address) && companion.associations.any { it.equals(address, ignoreCase = true) }) {
                companion.stopObservingDevicePresence(address)
            }
        }
        settings.edit().putStringSet("addresses", addresses).apply()
        PanelCompanionService.updateConnectionPolicy()
    }

    private fun complete(success: Boolean) {
        val entry = pending ?: return
        pending = null
        entry.result.success(success)
    }

    fun close() {
        complete(false)
        channel.setMethodCallHandler(null)
    }

    private companion object {
        const val REQUEST = 0x4350
    }
}

private fun panelCompanionPreferences(context: Context) =
    context.getSharedPreferences("panel_companion", Context.MODE_PRIVATE)

@Suppress("DEPRECATION")
@SuppressLint("MissingPermission")
class PanelCompanionService : CompanionDeviceService() {
    private val handler = Handler(Looper.getMainLooper())
    private val nearby = mutableSetOf<String>()
    private val links = mutableMapOf<String, BluetoothGatt>()
    private val adapter get() = getSystemService(BluetoothManager::class.java)?.adapter

    override fun onCreate() {
        super.onCreate()
        current = this
    }

    override fun onDeviceAppeared(address: String) {
        nearby.add(address.uppercase(Locale.ROOT))
        syncConnections()
    }

    override fun onDeviceAppeared(info: AssociationInfo) {
        info.deviceMacAddress?.toString()?.let(::onDeviceAppeared)
    }

    override fun onDeviceDisappeared(address: String) {
        val identity = address.uppercase(Locale.ROOT)
        nearby.remove(identity)
        closeLink(identity)
    }

    override fun onDeviceDisappeared(info: AssociationInfo) {
        info.deviceMacAddress?.toString()?.let(::onDeviceDisappeared)
    }

    private fun syncConnections() {
        val settings = panelCompanionPreferences(this)
        val eligible = if (!foreground && settings.getBoolean("enabled", false) &&
            checkSelfPermission(Manifest.permission.BLUETOOTH_CONNECT) == PackageManager.PERMISSION_GRANTED
        ) nearby.intersect(settings.getStringSet("addresses", emptySet()).orEmpty()) else emptySet()

        for (address in links.keys.toList()) if (address !in eligible) closeLink(address)
        for (address in eligible) {
            if (links.containsKey(address)) continue
            try {
                val device = adapter?.bondedDevices?.firstOrNull { it.address == address } ?: continue
                val link = device.connectGatt(this, true, callbacks(address), BluetoothDevice.TRANSPORT_LE)
                if (link != null) links[address] = link
            } catch (_: RuntimeException) {
                // Permission or Bluetooth can change while a presence callback is in flight.
            }
        }
    }

    private fun callbacks(address: String) = object : BluetoothGattCallback() {
        override fun onConnectionStateChange(gatt: BluetoothGatt, status: Int, newState: Int) {
            handler.post {
                if (links[address] !== gatt) return@post
                if (status == BluetoothGatt.GATT_SUCCESS && newState == BluetoothProfile.STATE_CONNECTED) {
                    try {
                        if (!gatt.discoverServices()) closeLink(address)
                    } catch (_: SecurityException) {
                        closeLink(address)
                    }
                } else if (status != BluetoothGatt.GATT_SUCCESS) {
                    closeLink(address)
                    handler.postDelayed({ syncConnections() }, 3000L)
                }
            }
        }

        override fun onServicesDiscovered(gatt: BluetoothGatt, status: Int) {
            handler.post {
                if (links[address] !== gatt) return@post
                val protectedRead = if (status == BluetoothGatt.GATT_SUCCESS) {
                    gatt.getService(controlUuid)?.getCharacteristic(telemetryUuid)
                } else null
                try {
                    if (protectedRead == null || !gatt.readCharacteristic(protectedRead)) closeLink(address)
                } catch (_: SecurityException) {
                    closeLink(address)
                }
            }
        }

        override fun onCharacteristicRead(gatt: BluetoothGatt, characteristic: BluetoothGattCharacteristic, status: Int) =
            finishRead(gatt, status)

        override fun onCharacteristicRead(
            gatt: BluetoothGatt,
            characteristic: BluetoothGattCharacteristic,
            value: ByteArray,
            status: Int,
        ) = finishRead(gatt, status)

        private fun finishRead(gatt: BluetoothGatt, status: Int) {
            if (status != BluetoothGatt.GATT_SUCCESS) handler.post {
                if (links[address] === gatt) closeLink(address)
            }
        }
    }

    private fun closeLink(address: String) {
        val link = links.remove(address) ?: return
        try {
            link.disconnect()
        } catch (_: SecurityException) {
        } finally {
            try {
                link.close()
            } catch (_: SecurityException) {
            }
        }
    }

    override fun onDestroy() {
        if (current === this) current = null
        handler.removeCallbacksAndMessages(null)
        for (address in links.keys.toList()) closeLink(address)
        super.onDestroy()
    }

    companion object {
        private val controlUuid = UUID.fromString("43534956-4354-1000-8000-00805f9b34fb")
        private val telemetryUuid = UUID.fromString("43534956-544c-1000-8000-00805f9b34fb")
        private var foreground = false
        private var current: PanelCompanionService? = null

        internal fun setForeground(value: Boolean) {
            foreground = value
            updateConnectionPolicy()
        }

        internal fun updateConnectionPolicy() {
            current?.syncConnections()
        }
    }
}
