package com.ljazg.hideck.hideck_mobile

import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel

class MainActivity : FlutterActivity() {
    private val recordingPlayer = RecordingPlayer()
    private var recordingChannel: MethodChannel? = null
    private var updateChannel: MethodChannel? = null

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        recordingChannel = MethodChannel(flutterEngine.dartExecutor.binaryMessenger, "hideck/recording")
        recordingChannel?.setMethodCallHandler(recordingPlayer::handle)
        updateChannel = MethodChannel(flutterEngine.dartExecutor.binaryMessenger, "hideck/app-updates")
        updateChannel?.setMethodCallHandler(AppUpdateInstaller(this)::handle)
    }

    override fun cleanUpFlutterEngine(flutterEngine: FlutterEngine) {
        recordingChannel?.setMethodCallHandler(null)
        recordingChannel = null
        updateChannel?.setMethodCallHandler(null)
        updateChannel = null
        recordingPlayer.release()
        super.cleanUpFlutterEngine(flutterEngine)
    }

    override fun onStart() {
        super.onStart()
        recordingPlayer.foreground = true
    }

    override fun onStop() {
        recordingPlayer.foreground = false
        recordingPlayer.pause()
        super.onStop()
    }
}
