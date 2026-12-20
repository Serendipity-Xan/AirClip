import java.io.File
import java.io.FileInputStream
import java.util.Properties

plugins {
    id("com.android.application")
    id("kotlin-android")
    // The Flutter Gradle Plugin must be applied after the Android and Kotlin Gradle plugins.
    id("dev.flutter.flutter-gradle-plugin")
}

fun resolveKeystoreFile(rawPath: String): File {
    val direct = File(rawPath)
    if (direct.isAbsolute) {
        return direct
    }
    val appRelative = file(rawPath)
    if (appRelative.exists()) {
        return appRelative
    }
    val rootRelative = rootProject.file(rawPath)
    if (rootRelative.exists()) {
        return rootRelative
    }
    return appRelative
}

val isCi = System.getenv("CI").equals("true", ignoreCase = true)

var releaseStoreFile: File? = null
var releaseStorePassword: String? = null
var releaseKeyAlias: String? = null
var releaseKeyPassword: String? = null
var releaseSigningSource: String? = null

// 1. Priority: environment variables (for GitHub Actions CI)
val envKeystorePath = System.getenv("AIRCLIP_KEYSTORE_PATH")?.trim().orEmpty()
val envKeystorePassword = System.getenv("AIRCLIP_KEYSTORE_PASSWORD")?.trim().orEmpty()
val envKeyAlias = System.getenv("AIRCLIP_KEY_ALIAS")?.trim().orEmpty()
val envKeyPassword = System.getenv("AIRCLIP_KEY_PASSWORD")?.trim().orEmpty()
val hasAnyEnvSigning = listOf(
    envKeystorePath,
    envKeystorePassword,
    envKeyAlias,
    envKeyPassword,
).any { it.isNotEmpty() }

if (hasAnyEnvSigning) {
    val missingEnvVars = buildList {
        if (envKeystorePath.isEmpty()) add("AIRCLIP_KEYSTORE_PATH")
        if (envKeystorePassword.isEmpty()) add("AIRCLIP_KEYSTORE_PASSWORD")
        if (envKeyAlias.isEmpty()) add("AIRCLIP_KEY_ALIAS")
        if (envKeyPassword.isEmpty()) add("AIRCLIP_KEY_PASSWORD")
    }
    if (missingEnvVars.isNotEmpty()) {
        val message = "[AirClip] Incomplete release signing environment variables; missing: ${missingEnvVars.joinToString(", ")}"
        if (isCi) {
            throw GradleException(message)
        } else {
            logger.warn("$message. Checking key.properties / debug fallback.")
        }
    } else {
        val ksFile = resolveKeystoreFile(envKeystorePath)
        if (!ksFile.isFile) {
            val message = "[AirClip] Release keystore file not found at '${ksFile.absolutePath}' (from AIRCLIP_KEYSTORE_PATH='$envKeystorePath')."
            if (isCi) {
                throw GradleException(message)
            } else {
                logger.warn("$message Checking key.properties / debug fallback.")
            }
        } else {
            releaseStoreFile = ksFile
            releaseStorePassword = envKeystorePassword
            releaseKeyAlias = envKeyAlias
            releaseKeyPassword = envKeyPassword
            releaseSigningSource = "environment variables"
        }
    }
}

// 2. Fallback: android/android/key.properties (for local release builds)
if (releaseStoreFile == null) {
    val keyPropertiesFile = rootProject.file("key.properties")
    if (keyPropertiesFile.isFile) {
        val props = Properties()
        FileInputStream(keyPropertiesFile).use { props.load(it) }
        val propStoreFile = props.getProperty("storeFile")?.trim().orEmpty()
        val propStorePassword = props.getProperty("storePassword")?.trim().orEmpty()
        val propKeyAlias = props.getProperty("keyAlias")?.trim().orEmpty()
        val propKeyPassword = props.getProperty("keyPassword")?.trim().orEmpty()

        val missingProps = buildList {
            if (propStoreFile.isEmpty()) add("storeFile")
            if (propStorePassword.isEmpty()) add("storePassword")
            if (propKeyAlias.isEmpty()) add("keyAlias")
            if (propKeyPassword.isEmpty()) add("keyPassword")
        }
        if (missingProps.isNotEmpty()) {
            val message = "[AirClip] key.properties is missing required fields: ${missingProps.joinToString(", ")}"
            if (isCi) {
                throw GradleException(message)
            } else {
                logger.warn("$message. Falling back to debug signing.")
            }
        } else {
            val ksFile = resolveKeystoreFile(propStoreFile)
            if (!ksFile.isFile) {
                val message = "[AirClip] Keystore file specified in key.properties not found at '${ksFile.absolutePath}' (storeFile='$propStoreFile')."
                if (isCi) {
                    throw GradleException(message)
                } else {
                    logger.warn("$message Falling back to debug signing.")
                }
            } else {
                releaseStoreFile = ksFile
                releaseStorePassword = propStorePassword
                releaseKeyAlias = propKeyAlias
                releaseKeyPassword = propKeyPassword
                releaseSigningSource = "key.properties"
            }
        }
    }
}

val hasReleaseSigning = releaseStoreFile != null

android {
    namespace = "com.airclip.airclip"
    compileSdk = 36
    ndkVersion = "27.0.12077973"

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_11
        targetCompatibility = JavaVersion.VERSION_11
    }

    kotlinOptions {
        jvmTarget = JavaVersion.VERSION_11.toString()
    }

    defaultConfig {
        applicationId = "com.airclip.airclip"
        minSdk = 24
        targetSdk = 35
        versionCode = flutter.versionCode
        versionName = flutter.versionName
        ndk { abiFilters.add("arm64-v8a") }
    }

    signingConfigs {
        if (hasReleaseSigning) {
            create("release") {
                storeFile = releaseStoreFile
                storePassword = releaseStorePassword
                keyAlias = releaseKeyAlias
                keyPassword = releaseKeyPassword
            }
        }
    }

    buildTypes {
        release {
            if (hasReleaseSigning) {
                logger.lifecycle("[AirClip] Release build configured with release keystore from $releaseSigningSource (${releaseStoreFile?.name}).")
                signingConfig = signingConfigs.getByName("release")
            } else {
                logger.lifecycle("[AirClip] Release keystore not configured (no AIRCLIP_KEYSTORE_* env vars or key.properties); falling back to debug signing.")
                signingConfig = signingConfigs.getByName("debug")
            }
            isMinifyEnabled = false
            isShrinkResources = false
        }
    }
}

dependencies {
    implementation("androidx.core:core-ktx:1.15.0")
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    // Kotlin compiles Android unit tests against the Android boot classpath.
    // Supply JDK HttpServer only to the host-side loopback test compiler.
    val httpServer = tasks.register<Jar>("prepareTestHttpServer") {
        val module = File(System.getProperty("java.home"), "jmods/jdk.httpserver.jmod")
        from(zipTree(module)) {
            include("classes/com/sun/net/httpserver/**")
            eachFile { path = path.removePrefix("classes/") }
            includeEmptyDirs = false
        }
        archiveFileName.set("test-httpserver.jar")
        destinationDirectory.set(layout.buildDirectory.dir("test-libs"))
    }
    testCompileOnly(files(httpServer))
    testImplementation("junit:junit:4.13.2")
    testImplementation("org.json:json:20240303")
}

flutter {
    source = "../.."
}
