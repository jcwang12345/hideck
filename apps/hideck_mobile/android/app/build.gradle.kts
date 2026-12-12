plugins {
    id("com.android.application")
    id("dev.flutter.flutter-gradle-plugin")
}

android {
    namespace = "com.ljazg.hideck.hideck_mobile"
    compileSdk = flutter.compileSdkVersion
    ndkVersion = flutter.ndkVersion

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    defaultConfig {
        applicationId = "com.ljazg.hideck.hideck_mobile.cloudsim"
        minSdk = flutter.minSdkVersion
        targetSdk = flutter.targetSdkVersion
        versionCode = flutter.versionCode
        versionName = flutter.versionName
    }

    val internalKey = rootProject.file("../.signing/debug.keystore")
    val debugSigning = signingConfigs.getByName("debug")
    if (internalKey.isFile) {
        debugSigning.storeFile = internalKey
    }

    val internalRelease = signingConfigs.create("internalRelease") {
        // Keep the existing certificate for updates to installed internal APKs.
        // A release build requires the project key even on a new build machine.
        storeFile = internalKey
        storePassword = debugSigning.storePassword
        keyAlias = debugSigning.keyAlias
        keyPassword = debugSigning.keyPassword
    }

    buildTypes {
        debug {
            ndk {
                abiFilters.addAll(listOf("armeabi-v7a", "arm64-v8a", "x86_64"))
            }
        }
        release {
            signingConfig = internalRelease
            ndk {
                abiFilters.add("arm64-v8a")
            }
        }
    }
}

kotlin {
    compilerOptions {
        jvmTarget = org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17
    }
}

flutter {
    source = "../.."
}
