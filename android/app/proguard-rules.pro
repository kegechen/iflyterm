# Keep JNI native bridge class & all native method signatures intact for libtsnetbridge.so
-keep class io.qzz.ifly.agychat.tsnet.TsnetBridge {
    native <methods>;
    *;
}
-keep class io.qzz.ifly.agychat.tsnet.** { *; }

# Keep Android WebView / ViewBinding / custom View classes safely
-keepattributes *Annotation*,Signature,InnerClasses,EnclosingMethod
-keep class io.qzz.ifly.agychat.ZoomableImageView {
    public <init>(android.content.Context);
    public <init>(android.content.Context, android.util.AttributeSet);
    public <init>(android.content.Context, android.util.AttributeSet, int);
}

# OkHttp / Okio optional platform classes
-dontwarn okhttp3.**
-dontwarn okio.**
-dontwarn javax.annotation.**
-dontwarn org.conscrypt.**
-dontwarn org.bouncycastle.**
-dontwarn org.openjsse.**

# Markwon Markdown renderer
-keep class io.noties.markwon.** { *; }
-dontwarn io.noties.markwon.**

# ZXing embedded QR scanner
-keep class com.journeyapps.barcodescanner.** { *; }
-keep class io.qzz.ifly.agychat.QrScanActivity { *; }
-dontwarn com.google.zxing.**

# Sherpa-ONNX JNI classes (voiceBeta flavor only)
-keep class com.k2fsa.sherpa.onnx.** { *; }
-dontwarn com.k2fsa.sherpa.onnx.**
-dontwarn org.apache.commons.compress.**
