package com.ljazg.hideck.hideck_mobile

import android.content.ClipData
import android.content.Intent
import android.content.pm.PackageInfo
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.core.content.FileProvider
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel
import java.io.File

internal class AppUpdateInstaller(private val activity: MainActivity) {
    private val manager = activity.packageManager
    private val packageName = activity.packageName

    fun handle(call: MethodCall, result: MethodChannel.Result) {
        try {
            when (call.method) {
                "versionCode" -> result.success(versionCode(manager.getPackageInfo(packageName, 0)))
                "versionName" -> result.success(manager.getPackageInfo(packageName, 0).versionName)
                "openAppSettings" -> {
                    activity.startActivity(
                        Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:$packageName"))
                    )
                    result.success(null)
                }
                "canInstall" -> result.success(canInstall())
                "openInstallSettings" -> {
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O && !canInstall()) {
                        activity.startActivity(
                            Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:$packageName"))
                        )
                    }
                    result.success(null)
                }
                "install" -> install(call.arguments as? Number, result)
                else -> result.notImplemented()
            }
        } catch (_: Exception) {
            result.error("install_unavailable", "无法打开安卓安装程序，请检查系统权限。", null)
        }
    }

    private fun canInstall(): Boolean =
        Build.VERSION.SDK_INT < Build.VERSION_CODES.O || manager.canRequestPackageInstalls()

    @Suppress("DEPRECATION")
    private fun versionCode(info: PackageInfo): Long =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) info.longVersionCode else info.versionCode.toLong()

    @Suppress("DEPRECATION")
    private fun signatures(info: PackageInfo): Set<String> {
        val values = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            info.signingInfo?.apkContentsSigners
        } else {
            info.signatures
        }
        return values.orEmpty().map { it.toCharsString() }.toSet()
    }

    @Suppress("DEPRECATION")
    private fun install(expectedVersion: Number?, result: MethodChannel.Result) {
        val file = File(activity.cacheDir, "app-updates/update.apk")
        val flags = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            PackageManager.GET_SIGNING_CERTIFICATES
        } else {
            PackageManager.GET_SIGNATURES
        }
        Thread {
            val valid = runCatching {
                val installed = manager.getPackageInfo(packageName, flags)
                val incoming = manager.getPackageArchiveInfo(file.absolutePath, flags)
                val incomingSigners = incoming?.let(::signatures).orEmpty()
                incoming != null && incoming.packageName == packageName &&
                    versionCode(incoming) == expectedVersion?.toLong() &&
                    versionCode(incoming) > versionCode(installed) &&
                    incomingSigners.isNotEmpty() && incomingSigners == signatures(installed)
            }.getOrDefault(false)

            activity.runOnUiThread {
                if (!valid) {
                    result.error("invalid_package", "安装包的签名、应用 ID 或版本与当前 sky-card 不匹配。", null)
                    return@runOnUiThread
                }
                if (activity.isFinishing || activity.isDestroyed || !canInstall()) {
                    result.error("install_unavailable", "请返回 sky-card 后重新检查更新。", null)
                    return@runOnUiThread
                }
                try {
                    val uri = FileProvider.getUriForFile(activity, "$packageName.app-updates", file)
                    val intent = Intent(Intent.ACTION_VIEW)
                        .setDataAndType(uri, "application/vnd.android.package-archive")
                        .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                    intent.clipData = ClipData.newRawUri("sky-card APK", uri)
                    activity.startActivity(intent)
                    result.success(null)
                } catch (_: Exception) {
                    result.error("install_unavailable", "无法打开安卓安装程序，请检查系统权限。", null)
                }
            }
        }.start()
    }
}
