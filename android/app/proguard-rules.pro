-keepattributes Signature, InnerClasses, EnclosingMethod
-keepattributes *Annotation*

-keep class com.google.gson.reflect.TypeToken { *; }
-keep class * extends com.google.gson.reflect.TypeToken
-keep class * extends com.google.gson.TypeAdapter

-keep class com.octara.maps.types.** { *; }
-keep class com.octara.maps.utils.Api$* { *; }
-keep class com.octara.maps.managers.FavoriteStop { *; }
