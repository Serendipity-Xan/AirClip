package com.airclip.airclip

import android.app.*
import android.content.Intent
import android.os.Build
import androidx.core.app.NotificationCompat

class ReceiveProgressService:Service(){
    override fun onBind(intent:Intent?)=null
    override fun onStartCommand(intent:Intent?,flags:Int,startId:Int):Int {
        val channel="airclip_active_receive"
        if(Build.VERSION.SDK_INT>=26) getSystemService(NotificationManager::class.java).createNotificationChannel(NotificationChannel(channel,"接收任务",NotificationManager.IMPORTANCE_LOW))
        val open=PendingIntent.getActivity(this,0,Intent(this,MainActivity::class.java),PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        startForeground(8019,NotificationCompat.Builder(this,channel).setSmallIcon(android.R.drawable.stat_sys_download).setContentTitle("AirClip · 接收任务").setContentText("打开传输记录可暂停、继续或删除任务").setOngoing(true).setContentIntent(open).build())
        if(TransferTasks.snapshot().none {it["sending"]==false})stopSelf(startId)
        return START_NOT_STICKY
    }
    override fun onTimeout(startId:Int,fgsType:Int){stopSelf()}
}
