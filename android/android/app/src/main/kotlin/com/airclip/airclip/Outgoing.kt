package com.airclip.airclip

import okhttp3.Request
import org.json.JSONObject
import java.util.concurrent.TimeUnit
import java.net.URLEncoder

object Outgoing {
    fun fetch(cfg:AirClipConfig, id:String?):List<Map<String,Any>> {
        if(!cfg.effectiveVpsEnabled) return emptyList()
        val base=cfg.normalizedServerUrl()+"/api/v1/relay/outgoing"
        val path=if(id==null)"" else "/"+URLEncoder.encode(id,"UTF-8")
        val builder=Request.Builder().url(base+path+"?device_id="+URLEncoder.encode(cfg.deviceId,"UTF-8")).header("Authorization","Bearer "+cfg.token)
        if(id!=null) builder.delete()
        AirClipNet.relayHttpClient.newBuilder().callTimeout(6,TimeUnit.SECONDS).build().newCall(builder.build()).execute().use {r->
            check(r.isSuccessful)
            if(id!=null)return emptyList()
            val list=JSONObject(r.body?.string().orEmpty()).getJSONArray("items")
            return (0 until list.length()).map { i -> val item=list.getJSONObject(i);mapOf("id" to item.getString("transfer_id"),"name" to item.optString("filename"),"expires" to item.getLong("expires_at")) }
        }
    }
}
