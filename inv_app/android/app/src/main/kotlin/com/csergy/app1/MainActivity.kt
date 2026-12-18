package com.csergy.app1

import android.content.Intent
import android.os.Build
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine

class MainActivity : FlutterActivity() {
    private var appUpdates: AppUpdateChannel? = null
    private var panelCompanion: PanelCompanionChannel? = null
    @Volatile internal var isUpdateForeground = false
        private set

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        // 自研 WiFi 扫描通道（替代停更的 wifi_scan 插件，消除 KGP 警告）
        flutterEngine.plugins.add(WifiScanPlugin())
        // 自研环境光通道（扫码页暗光补光检测用）
        flutterEngine.plugins.add(AmbientLightPlugin())
        appUpdates = AppUpdateChannel(this, flutterEngine.dartExecutor.binaryMessenger)
        panelCompanion = PanelCompanionChannel(this, flutterEngine.dartExecutor.binaryMessenger)
    }

    override fun onStart() {
        super.onStart()
        if (Build.VERSION.SDK_INT >= 31) PanelCompanionService.setForeground(true)
    }

    override fun onStop() {
        if (Build.VERSION.SDK_INT >= 31) PanelCompanionService.setForeground(false)
        super.onStop()
    }

    @Deprecated("Android companion consent returns via Activity results")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        if (panelCompanion?.onActivityResult(requestCode, resultCode) != true) {
            super.onActivityResult(requestCode, resultCode, data)
        }
    }

    override fun onResume() {
        super.onResume()
        isUpdateForeground = true
    }

    override fun onPause() {
        isUpdateForeground = false
        super.onPause()
    }

    override fun cleanUpFlutterEngine(flutterEngine: FlutterEngine) {
        appUpdates?.close()
        appUpdates = null
        panelCompanion?.close()
        panelCompanion = null
        super.cleanUpFlutterEngine(flutterEngine)
    }
}
