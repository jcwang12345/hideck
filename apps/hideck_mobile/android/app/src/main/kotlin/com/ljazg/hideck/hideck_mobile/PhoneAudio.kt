package com.ljazg.hideck.hideck_mobile

import android.app.Activity
import android.content.Intent
import android.media.AudioAttributes
import android.media.AudioDeviceInfo
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.media.MediaPlayer
import android.media.RingtoneManager
import android.net.Uri
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel

internal class PhoneAudio(private val activity: Activity) {
    private val audio = activity.getSystemService(AudioManager::class.java)
    private val preferences = activity.getSharedPreferences("phone-audio", Activity.MODE_PRIVATE)
    private val handler = Handler(Looper.getMainLooper())
    private val stopExpiredRing = Runnable { stopRinging() }
    private var ringPlayer: MediaPlayer? = null
    private var picker: MethodChannel.Result? = null
    private var previousMode: Int? = null
    private var focus: AudioFocusRequest? = null

    companion object {
        const val PICK_RINGTONE = 12431
        val ownsCommunicationRouting: Boolean
            get() = Build.VERSION.SDK_INT >= Build.VERSION_CODES.S
    }

    fun handle(call: MethodCall, result: MethodChannel.Result) {
        try {
            when (call.method) {
                "beginCall" -> {
                    beginCall()
                    result.success(ownsCommunicationRouting)
                }
                "endCall" -> {
                    endCall()
                    result.success(null)
                }
                "outputs" -> result.success(outputs())
                "selectOutput" -> result.success(selectOutput(call.arguments as? String))
                "ringtoneTitle" -> result.success(ringtoneTitle())
                "chooseRingtone" -> chooseRingtone(result)
                "ring" -> {
                    ring()
                    result.success(null)
                }
                "stopRinging" -> {
                    stopRinging()
                    result.success(null)
                }
                else -> result.notImplemented()
            }
        } catch (_: Exception) {
            result.error("phone_audio", "Android 音频操作失败", null)
        }
    }

    private fun beginCall() {
        stopRinging()
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S || previousMode != null) return
        previousMode = audio.mode
        val request = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT)
            .setAudioAttributes(
                AudioAttributes.Builder()
                    .setUsage(AudioAttributes.USAGE_VOICE_COMMUNICATION)
                    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                    .build()
            )
            .setOnAudioFocusChangeListener { }
            .build()
        focus = request
        audio.requestAudioFocus(request)
        audio.mode = AudioManager.MODE_IN_COMMUNICATION
    }

    private fun endCall() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) return
        val mode = previousMode ?: return
        previousMode = null
        try {
            audio.clearCommunicationDevice()
            if (audio.mode == AudioManager.MODE_IN_COMMUNICATION) audio.mode = mode
        } finally {
            focus?.let { audio.abandonAudioFocusRequest(it) }
            focus = null
        }
    }

    @Suppress("DEPRECATION")
    private fun outputs(): Map<String, Any?> {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            return mapOf(
                "managed" to true,
                "available" to audio.availableCommunicationDevices.mapNotNull { outputOf(it) }.distinct(),
                "current" to audio.communicationDevice?.let { outputOf(it) }
            )
        }
        val connected = audio.getDevices(AudioManager.GET_DEVICES_OUTPUTS).mapNotNull { outputOf(it) }
        return mapOf(
            "managed" to false,
            "available" to connected.distinct(),
            "current" to when {
                audio.isBluetoothScoOn -> "bluetooth"
                audio.isSpeakerphoneOn -> "speaker"
                "wired-headset" in connected -> "wired-headset"
                "earpiece" in connected -> "earpiece"
                "speaker" in connected -> "speaker"
                else -> null
            }
        )
    }

    private fun outputOf(device: AudioDeviceInfo): String? = when (device.type) {
        AudioDeviceInfo.TYPE_BUILTIN_EARPIECE -> "earpiece"
        AudioDeviceInfo.TYPE_BUILTIN_SPEAKER -> "speaker"
        AudioDeviceInfo.TYPE_BLUETOOTH_SCO, AudioDeviceInfo.TYPE_BLE_HEADSET,
        AudioDeviceInfo.TYPE_BLE_SPEAKER, AudioDeviceInfo.TYPE_HEARING_AID -> "bluetooth"
        AudioDeviceInfo.TYPE_WIRED_HEADSET, AudioDeviceInfo.TYPE_WIRED_HEADPHONES,
        AudioDeviceInfo.TYPE_USB_HEADSET -> "wired-headset"
        else -> null
    }

    private fun selectOutput(output: String?): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S || previousMode == null || output == null) return false
        val devices = audio.availableCommunicationDevices
        val current = audio.communicationDevice
        if (current != null && outputOf(current) == output && devices.any { it.id == current.id }) return true
        val device = devices.firstOrNull { outputOf(it) == output } ?: return false
        return audio.setCommunicationDevice(device)
    }

    private fun selectedRingtone(): Uri =
        preferences.getString("ringtone", null)?.let(Uri::parse) ?: Settings.System.DEFAULT_RINGTONE_URI

    private fun ringtoneTitle(): String {
        val uri = selectedRingtone()
        if (RingtoneManager.isDefault(uri)) return "系统默认铃声"
        return try {
            RingtoneManager.getRingtone(activity, uri)?.getTitle(activity) ?: "系统默认铃声"
        } catch (_: Exception) {
            "系统默认铃声"
        }
    }

    @Suppress("DEPRECATION")
    private fun chooseRingtone(result: MethodChannel.Result) {
        if (picker != null) {
            result.error("ringtone_picker_busy", "铃声选择器已打开", null)
            return
        }
        val intent = Intent(RingtoneManager.ACTION_RINGTONE_PICKER)
            .putExtra(RingtoneManager.EXTRA_RINGTONE_TYPE, RingtoneManager.TYPE_RINGTONE)
            .putExtra(RingtoneManager.EXTRA_RINGTONE_TITLE, "选择 sky-card 来电铃声")
            .putExtra(RingtoneManager.EXTRA_RINGTONE_SHOW_DEFAULT, true)
            .putExtra(RingtoneManager.EXTRA_RINGTONE_SHOW_SILENT, false)
            .putExtra(RingtoneManager.EXTRA_RINGTONE_EXISTING_URI, selectedRingtone())
            .putExtra(RingtoneManager.EXTRA_RINGTONE_DEFAULT_URI, Settings.System.DEFAULT_RINGTONE_URI)
        activity.startActivityForResult(intent, PICK_RINGTONE)
        picker = result
    }

    @Suppress("DEPRECATION")
    fun acceptRingtone(resultCode: Int, data: Intent?) {
        val result = picker ?: return
        picker = null
        if (resultCode != Activity.RESULT_OK || data == null) {
            result.success(null)
            return
        }
        val uri = data.getParcelableExtra<Uri>(RingtoneManager.EXTRA_RINGTONE_PICKED_URI)
            ?: Settings.System.DEFAULT_RINGTONE_URI
        preferences.edit().putString("ringtone", uri.toString()).apply()
        result.success(ringtoneTitle())
    }

    private fun ring() {
        stopRinging()
        if (audio.ringerMode != AudioManager.RINGER_MODE_NORMAL) return
        handler.postDelayed(stopExpiredRing, 90_000)
        playRingtone(selectedRingtone())
    }

    private fun playRingtone(uri: Uri) {
        val player = MediaPlayer()
        ringPlayer = player
        try {
            player.setAudioAttributes(
                AudioAttributes.Builder()
                    .setUsage(AudioAttributes.USAGE_NOTIFICATION_RINGTONE)
                    .setContentType(AudioAttributes.CONTENT_TYPE_SONIFICATION)
                    .build()
            )
            player.setDataSource(activity, uri)
            player.isLooping = true
            player.setOnPreparedListener {
                if (ringPlayer === it) {
                    try {
                        it.start()
                    } catch (_: IllegalStateException) {
                        fallbackRingtone(uri)
                    }
                }
            }
            player.setOnErrorListener { failed, _, _ ->
                if (ringPlayer === failed) fallbackRingtone(uri)
                true
            }
            player.prepareAsync()
        } catch (_: Exception) {
            fallbackRingtone(uri)
        }
    }

    private fun fallbackRingtone(uri: Uri) {
        releaseRingtone()
        if (!RingtoneManager.isDefault(uri)) playRingtone(Settings.System.DEFAULT_RINGTONE_URI)
    }

    private fun stopRinging() {
        handler.removeCallbacks(stopExpiredRing)
        releaseRingtone()
    }

    private fun releaseRingtone() {
        ringPlayer?.release()
        ringPlayer = null
    }

    fun release() {
        picker?.success(null)
        picker = null
        stopRinging()
        endCall()
    }
}
