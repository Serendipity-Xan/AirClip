package com.airclip.airclip

import android.content.SharedPreferences

/** Local display name only. Pairing IDs, certificates and peer aliases never enter this migration. */
internal class PhoneName(brand: String, model: String) {
    private val legacy = when {
        model.isBlank() -> "Android Device"
        brand.isNotBlank() && !model.startsWith(brand, ignoreCase = true) ->
            "${brand.replaceFirstChar { it.uppercase() }} $model"
        else -> model
    }
    private val product = productName(brand, model)

    // Called under the same Routes monitor as saveConfig. No stored name means follow the system.
    fun read(prefs: SharedPreferences): String {
        val saved = prefs.getString(NAME, null) ?: return product
        if (saved.isNotBlank() && prefs.getBoolean(CUSTOM, false)) return saved
        if (saved.isBlank() || saved == legacy) {
            prefs.edit().remove(NAME).remove(CUSTOM).apply()
            return product
        }
        prefs.edit().putBoolean(CUSTOM, true).apply()
        return saved
    }

    fun saveCustom(editor: SharedPreferences.Editor, value: String) {
        editor.putString(NAME, value).putBoolean(CUSTOM, true)
    }

    private companion object {
        const val NAME = "device_name"
        const val CUSTOM = "device_name_custom"

        // MODEL may be a regulatory code. Only accept known consumer product families.
        fun productName(brand: String, model: String): String {
            val maker = brand.lowercase()
            val label = when (maker) {
                "xiaomi", "小米" -> "小米"
                "redmi", "红米" -> "红米"
                "huawei" -> "华为"
                "honor" -> "荣耀"
                "samsung" -> "三星"
                "oneplus" -> "一加"
                "google" -> "Google"
                "vivo", "oppo", "realme", "motorola", "poco" -> brand
                else -> brand.takeIf { maker != "unknown" && it.matches(Regex("[\\p{L} ]{2,20}")) } ?: "Android"
            }
            if (label == "小米" && model.matches(Regex("(?:(?:Xiaomi|小米) )?24129PN74C", RegexOption.IGNORE_CASE))) {
                return "小米 15"
            }
            val family = when (label) {
                "小米" -> "(?:Xiaomi|小米) (?:[0-9]{1,2}[ST]?)(?: Pro| Ultra| Lite| Max)?"
                "红米" -> "(?:Redmi|红米) (?:Note |K)?[0-9]{1,2}[ST]?(?: Pro\\+?| Ultra)?"
                "Google" -> "Pixel (?:[0-9]{1,2}a?|Fold)(?: Pro)?(?: XL| Fold)?"
                "三星" -> "(?:Samsung )?Galaxy (?:[SMA][0-9]{1,2}|Z (?:Fold|Flip)[0-9])(?: Ultra|\\+| FE)?"
                else -> null
            }
            if (family != null && model.matches(Regex(family, RegexOption.IGNORE_CASE))) {
                return if (label == "小米" || label == "红米") "$label ${model.substringAfter(' ')}" else model
            }
            return "${label}手机"
        }
    }
}
