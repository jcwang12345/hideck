package com.ljazg.hideck.hideck_mobile

import android.content.Intent
import com.cloudwebrtc.webrtc.audio.AudioSwitchManager
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel

class MainActivity : FlutterActivity() {
    private val recordingPlayer = RecordingPlayer()
    private var recordingChannel: MethodChannel? = null
    private var updateChannel: MethodChannel? = null
    private var phoneAudioChannel: MethodChannel? = null
    private val phoneAudio by lazy { PhoneAudio(this) }

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        AudioSwitchManager.setAudioSessionManagementEnabled(!PhoneAudio.ownsCommunicationRouting)
        super.configureFlutterEngine(flutterEngine)
        phoneAudioChannel = MethodChannel(flutterEngine.dartExecutor.binaryMessenger, "hideck/phone-audio")
        phoneAudioChannel?.setMethodCallHandler(phoneAudio::handle)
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
        phoneAudioChannel?.setMethodCallHandler(null)
        phoneAudioChannel = null
        phoneAudio.release()
        super.cleanUpFlutterEngine(flutterEngine)
    }

    @Suppress("DEPRECATION")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode == PhoneAudio.PICK_RINGTONE) phoneAudio.acceptRingtone(resultCode, data)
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
