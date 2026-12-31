plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

android {
    namespace = "io.qzz.ifly.agychat"
    compileSdk = 35

    defaultConfig {
        applicationId = "io.qzz.ifly.term"
        minSdk = 24
        targetSdk = 35
        versionCode = 46
        versionName = "1.1.1"
        manifestPlaceholders["appLabel"] = "iFlyTerm"
        buildConfigField("boolean", "IS_VOICE_BETA", "false")

        ndk {
            abiFilters += listOf("arm64-v8a")
        }
    }

    flavorDimensions += "tier"
    productFlavors {
        create("standard") {
            dimension = "tier"
            manifestPlaceholders["appLabel"] = "iFlyTerm"
            buildConfigField("boolean", "IS_VOICE_BETA", "false")
        }
        create("voiceBeta") {
            dimension = "tier"
            // Same applicationId ("io.qzz.ifly.term") for seamless in-place switch between
            // standard and beta channels; keep odd versionCode = standard + 1 so same-version
            // standard -> beta (46 -> 47) and next-version beta -> standard (47 -> 48) both
            // strictly increment without Android downgrade rejection.
            versionCode = 47
            versionName = "1.1.1-beta"
            manifestPlaceholders["appLabel"] = "iFlyTerm Beta"
            buildConfigField("boolean", "IS_VOICE_BETA", "true")
        }
    }

    val releaseStorePath = System.getenv("RELEASE_STORE_FILE")
        ?: (project.findProperty("RELEASE_STORE_FILE") as String?)
    val releaseStorePassword = System.getenv("RELEASE_STORE_PASSWORD")
        ?: (project.findProperty("RELEASE_STORE_PASSWORD") as String?)
    val releaseKeyAlias = System.getenv("RELEASE_KEY_ALIAS")
        ?: (project.findProperty("RELEASE_KEY_ALIAS") as String?)
    val releaseKeyPassword = System.getenv("RELEASE_KEY_PASSWORD")
        ?: (project.findProperty("RELEASE_KEY_PASSWORD") as String?)
    val hasReleaseSigning = !releaseStorePath.isNullOrBlank() &&
        !releaseStorePassword.isNullOrBlank() &&
        !releaseKeyAlias.isNullOrBlank() &&
        !releaseKeyPassword.isNullOrBlank()

    signingConfigs {
        if (hasReleaseSigning) {
            create("release") {
                storeFile = file(releaseStorePath!!)
                storePassword = releaseStorePassword
                keyAlias = releaseKeyAlias
                keyPassword = releaseKeyPassword
                enableV1Signing = true
                enableV2Signing = true
                enableV3Signing = true
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro"
            )
            if (hasReleaseSigning) {
                signingConfig = signingConfigs.getByName("release")
            }
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }

    buildFeatures {
        viewBinding = true
        buildConfig = true
    }

    packaging {
        jniLibs {
            useLegacyPackaging = true
        }
    }
}

dependencies {
    implementation("androidx.core:core-ktx:1.15.0")
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("com.google.android.material:material:1.12.0")
    implementation("androidx.recyclerview:recyclerview:1.3.2")
    implementation("androidx.swiperefreshlayout:swiperefreshlayout:1.1.0")
    implementation("androidx.activity:activity-ktx:1.9.3")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.9.0")
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("io.noties.markwon:core:4.6.2")
    implementation("io.noties.markwon:ext-strikethrough:4.6.2")
    implementation("io.noties.markwon:ext-tables:4.6.2")
    implementation("com.journeyapps:zxing-android-embedded:4.3.0")
    implementation("org.apache.commons:commons-compress:1.26.2")
    add("voiceBetaImplementation", files("libs/sherpa-onnx-static-link-onnxruntime-1.13.8.aar"))
    testImplementation("junit:junit:4.13.2")
}
