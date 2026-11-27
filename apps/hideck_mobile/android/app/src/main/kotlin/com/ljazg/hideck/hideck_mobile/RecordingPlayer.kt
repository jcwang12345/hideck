package com.ljazg.hideck.hideck_mobile

import android.media.AudioAttributes
import android.media.MediaPlayer
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel.Result
import java.io.IOException

internal class RecordingPlayer {
    var foreground = false
    private var path: String? = null
    private var player: MediaPlayer? = null
    private var preparing: Result? = null

    fun handle(call: MethodCall, result: Result) {
        val requestedPath = call.argument<String>("path")
        try {
            when (call.method) {
                "open" -> {
                    if (requestedPath.isNullOrBlank()) {
                        result.error("recording_player", "录音文件不可用", null)
                        return
                    }
                    open(requestedPath, result)
                }
                "close" -> {
                    if (path == requestedPath) release()
                    result.success(null)
                }
                "status", "play", "pause", "seek" -> {
                    val audio = player
                    if (audio == null || requestedPath != path || preparing != null) {
                        result.error("recording_player", "录音播放器不可用", null)
                        return
                    }
                    when (call.method) {
                        "play" -> if (foreground) audio.start()
                        "pause" -> if (audio.isPlaying) audio.pause()
                        "seek" -> audio.seekTo((call.argument<Int>("position") ?: 0).coerceIn(0, audio.duration))
                    }
                    result.success(mapOf("duration" to audio.duration,
                        "position" to audio.currentPosition, "playing" to audio.isPlaying))
                }
                else -> result.notImplemented()
            }
        } catch (_: IllegalStateException) {
            result.error("recording_player", "无法播放录音", null)
        }
    }

    private fun open(source: String, result: Result) {
        release()
        val audio = MediaPlayer()
        path = source
        player = audio
        preparing = result
        try {
            audio.setAudioAttributes(AudioAttributes.Builder()
                .setUsage(AudioAttributes.USAGE_MEDIA)
                .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                .build())
            audio.setOnPreparedListener {
                if (player === audio) {
                    preparing?.success(null)
                    preparing = null
                }
            }
            audio.setOnErrorListener { _, _, _ ->
                if (player === audio) release("无法读取录音文件")
                true
            }
            audio.setDataSource(source)
            audio.prepareAsync()
        } catch (_: IOException) {
            release("无法读取录音文件")
        } catch (_: IllegalArgumentException) {
            release("录音文件不可用")
        } catch (_: IllegalStateException) {
            release("无法播放录音")
        }
    }

    fun pause() {
        if (preparing != null) return
        val audio = player ?: return
        try {
            if (audio.isPlaying) audio.pause()
        } catch (_: IllegalStateException) {
            release("无法暂停录音")
        }
    }

    fun release(message: String = "录音播放器已关闭") {
        val result = preparing
        preparing = null
        val audio = player
        player = null
        path = null
        audio?.release()
        result?.error("recording_player", message, null)
    }
}
