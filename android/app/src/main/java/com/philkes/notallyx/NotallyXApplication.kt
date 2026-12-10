package com.philkes.notallyx

import android.app.Activity
import android.app.ActivityManager
import android.app.Application
import android.content.ContextWrapper
import android.content.Intent
import android.content.IntentFilter
import android.content.res.Configuration
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.Process
import android.util.Log
import androidx.appcompat.app.AppCompatDelegate
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.PeriodicWorkRequest
import androidx.work.WorkInfo
import androidx.work.WorkManager
import cat.ereza.customactivityoncrash.config.CaocConfig
import com.google.android.material.color.DynamicColors
import com.philkes.notallyx.NotallyXApplication.Companion.AUTO_REMOVE_DELETED_NOTES
import com.philkes.notallyx.NotallyXApplication.Companion.TAG
import com.philkes.notallyx.data.NotallyDatabase
import com.philkes.notallyx.di.appModules
import com.philkes.notallyx.presentation.setEnabledSecureFlag
import com.philkes.notallyx.presentation.viewmodel.preference.BiometricLock
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences
import com.philkes.notallyx.presentation.viewmodel.preference.NotallyXPreferences.Companion.EMPTY_PATH
import com.philkes.notallyx.presentation.viewmodel.preference.Theme
import com.philkes.notallyx.presentation.viewmodel.preference.withPrevious
import com.philkes.notallyx.presentation.widget.WidgetProvider
import com.philkes.notallyx.sync.SyncManager
import com.philkes.notallyx.utils.AutoRemoveDeletedNotesWorker
import com.philkes.notallyx.utils.ErrorActivity
import com.philkes.notallyx.utils.PidCrashDataCollector
import com.philkes.notallyx.utils.PinnedNotificationManager
import com.philkes.notallyx.utils.backup.AUTO_BACKUP_WORK_NAME
import com.philkes.notallyx.utils.backup.autoBackupOnSave
import com.philkes.notallyx.utils.backup.cancelAutoBackup
import com.philkes.notallyx.utils.backup.containsNonCancelled
import com.philkes.notallyx.utils.backup.createBackup
import com.philkes.notallyx.utils.backup.deleteModifiedNoteBackup
import com.philkes.notallyx.utils.backup.isEqualTo
import com.philkes.notallyx.utils.backup.modifiedNoteBackupExists
import com.philkes.notallyx.utils.backup.scheduleAutoBackup
import com.philkes.notallyx.utils.backup.updateAutoBackup
import com.philkes.notallyx.utils.log
import com.philkes.notallyx.utils.security.UnlockReceiver
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.MainScope
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.koin.android.ext.koin.androidContext
import org.koin.android.ext.koin.androidLogger
import org.koin.core.context.GlobalContext
import org.koin.core.context.startKoin
import org.koin.core.logger.Level

class NotallyXApplication : Application(), Application.ActivityLifecycleCallbacks {

    private val applicationScope = CoroutineScope(Dispatchers.Main + SupervisorJob())
    private lateinit var preferences: NotallyXPreferences
    private var unlockReceiver: UnlockReceiver? = null
    private var startedActivities = 0
    private var syncInProcess = false
    private var lastNightMode = Configuration.UI_MODE_NIGHT_UNDEFINED
    private val handler = Handler(Looper.getMainLooper())
    /** Rotation, theme changes and system pickers stop all activities for a moment. */
    private val toBackground = Runnable { SyncManager.get(this).setForeground(false) }

    val locked = MutableStateFlow(true)

    override fun onCreate() {
        super.onCreate()
        if (GlobalContext.getOrNull() == null) {
            startKoin {
                androidLogger(if (BuildConfig.DEBUG) Level.DEBUG else Level.ERROR)
                androidContext(this@NotallyXApplication)
                modules(appModules)
            }
        }
        CaocConfig.Builder.create()
            .errorActivity(ErrorActivity::class.java)
            .customCrashDataCollector(PidCrashDataCollector())
            .apply()
        registerActivityLifecycleCallbacks(this)
        preferences = NotallyXPreferences.getInstance(this)
        lastNightMode = resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK
        if (preferences.useDynamicColors.value) {
            if (DynamicColors.isDynamicColorAvailable()) {
                DynamicColors.applyToActivitiesIfAvailable(this)
            }
        } else {
            setTheme(R.style.AppTheme)
        }
        // The crash screen has its own process: it must not open the database or sync.
        if (isTestRunner() || !isMainProcess()) return
        syncInProcess = true
        restorePinnedNotifications()
        SyncManager.get(this).start()

        applicationScope.launch {
            preferences.theme.flow.withPrevious().collect { (oldTheme, theme) ->
                when (theme) {
                    Theme.DARK,
                    Theme.SUPER_DARK ->
                        AppCompatDelegate.setDefaultNightMode(AppCompatDelegate.MODE_NIGHT_YES)

                    Theme.LIGHT ->
                        AppCompatDelegate.setDefaultNightMode(AppCompatDelegate.MODE_NIGHT_NO)

                    Theme.FOLLOW_SYSTEM ->
                        AppCompatDelegate.setDefaultNightMode(
                            AppCompatDelegate.MODE_NIGHT_FOLLOW_SYSTEM
                        )
                }
                if (oldTheme != null) {
                    WidgetProvider.updateWidgets(
                        this@NotallyXApplication,
                        locked = preferences.isLockEnabled && locked.value,
                    )
                }
            }
        }

        applicationScope.launch {
            preferences.backupsFolder.flow.withPrevious().collect {
                (backupFolderBefore, backupFolder) ->
                checkUpdatePeriodicBackup(
                    backupFolderBefore,
                    backupFolder,
                    preferences.periodicBackups.value.periodInDays.toLong(),
                    execute = true,
                )
                checkUpdateAutoBackupOnSave(backupFolderBefore, backupFolder)
            }
        }

        applicationScope.launch {
            // Nothing refreshes the on-save zip while backup on save is off, so a switch from off
            // to on makes one full export at once. Later saves write it again.
            preferences.backupOnSave.flow.withPrevious().collect { (onSaveBefore, onSave) ->
                val backupFolder = preferences.backupsFolder.value
                if (onSaveBefore == false && onSave && backupFolder != EMPTY_PATH) {
                    runOnIODispatcher {
                        val password =
                            preferences.backupPasswordOrNull() ?: return@runOnIODispatcher
                        autoBackupOnSave(backupFolder, password, null)
                    }
                }
            }
        }

        applicationScope.launch {
            preferences.periodicBackups.flow.collect { value ->
                val backupFolder = preferences.backupsFolder.value
                checkUpdatePeriodicBackup(backupFolder, backupFolder, value.periodInDays.toLong())
            }
        }

        applicationScope.launch {
            preferences.autoRemoveDeletedNotesAfterDays.flow.collect { value ->
                checkUpdateAutoRemoveOldDeletedNotes(value)
            }
        }

        val filter = IntentFilter().apply { addAction(Intent.ACTION_SCREEN_OFF) }
        applicationScope.launch {
            preferences.biometricLock.flow.collect { biometricLock ->
                if (biometricLock == BiometricLock.ENABLED) {
                    if (unlockReceiver == null) {
                        unlockReceiver = UnlockReceiver(this@NotallyXApplication)
                        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                            registerReceiver(unlockReceiver, filter, RECEIVER_NOT_EXPORTED)
                        } else {
                            registerReceiver(unlockReceiver, filter)
                        }
                    }
                } else {
                    unlockReceiver?.let { unregisterReceiver(it) }
                    unlockReceiver = null
                    if (locked.value) {
                        locked.value = false
                    }
                }
            }
        }

        applicationScope.launch {
            locked.collect { isLocked ->
                WidgetProvider.updateWidgets(
                    this@NotallyXApplication,
                    locked = preferences.isLockEnabled && isLocked,
                )
            }
        }

        // Not on the main thread: the encrypted preferences and the backup folder are slow to read.
        applicationScope.launch(Dispatchers.IO) {
            if (preferences.backupPasswordOrNull() == null) return@launch
            preferences.backupPassword.flow.withPrevious().collect {
                (previousBackupPassword, backupPassword) ->
                if (preferences.backupOnSave.value) {
                    val backupPath = preferences.backupsFolder.value
                    if (backupPath != EMPTY_PATH) {
                        if (
                            !modifiedNoteBackupExists(backupPath) ||
                                (previousBackupPassword != null &&
                                    previousBackupPassword != backupPassword)
                        ) {
                            deleteModifiedNoteBackup(backupPath)
                            runOnIODispatcher {
                                autoBackupOnSave(
                                    backupPath,
                                    savedNote = null,
                                    password = backupPassword,
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    /** The widgets have the colors of the system theme: a change of the dark mode redraws them. */
    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        val nightMode = newConfig.uiMode and Configuration.UI_MODE_NIGHT_MASK
        if (nightMode == lastNightMode) return
        lastNightMode = nightMode
        if (syncInProcess && preferences.theme.value == Theme.FOLLOW_SYSTEM) {
            WidgetProvider.updateWidgets(this, locked = preferences.isLockEnabled && locked.value)
        }
    }

    private fun isMainProcess(): Boolean {
        val name =
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) Application.getProcessName()
            else
                (getSystemService(ACTIVITY_SERVICE) as? ActivityManager)
                    ?.runningAppProcesses
                    ?.firstOrNull { it.pid == Process.myPid() }
                    ?.processName
        return name == null || name == packageName
    }

    private fun folderChanged(folderBefore: String?, folderAfter: String): Boolean {
        if (folderBefore == null || folderAfter == EMPTY_PATH) {
            return false
        }
        return folderBefore != folderAfter
    }

    internal fun restorePinnedNotifications() {
        val database =
            try {
                NotallyDatabase.getDatabase(this@NotallyXApplication)
            } catch (e: Exception) {
                log(
                    TAG,
                    "Could not restore pinned notifications since failed to get database",
                    throwable = e,
                )
                return
            }
        runOnIODispatcher {
            val allPinnedToStatusNotes =
                try {
                    database.value!!.getBaseNoteDao().getAllPinnedToStatusNotes()
                } catch (e: Exception) {
                    log(TAG, "Could not restore pinned notifications", throwable = e)
                    return@runOnIODispatcher
                }
            allPinnedToStatusNotes.forEach { note ->
                if (note.isPinnedToStatus) {
                    PinnedNotificationManager.notify(this@NotallyXApplication, note)
                }
            }
            Log.d(TAG, "Restored ${allPinnedToStatusNotes.size} pinned notifications")
        }
    }

    private fun checkUpdatePeriodicBackup(
        backupFolderBefore: String?,
        backupFolder: String,
        periodInDays: Long,
        execute: Boolean = false,
    ) {
        val workManager = getWorkManagerSafe() ?: return
        applicationScope.launch {
            val workInfos = workManager.getWorkInfosForUniqueWorkFlow(AUTO_BACKUP_WORK_NAME).first()
            if (backupFolder == EMPTY_PATH || periodInDays < 1) {
                if (workInfos?.containsNonCancelled() == true) {
                    workManager.cancelAutoBackup()
                }
            } else if (
                workInfos.isNullOrEmpty() ||
                    workInfos.all { it.state == WorkInfo.State.CANCELLED } ||
                    folderChanged(backupFolderBefore, backupFolder)
            ) {
                workManager.scheduleAutoBackup(this@NotallyXApplication, periodInDays)
                if (execute) {
                    runOnIODispatcher { createBackup() }
                }
            } else if (
                workInfos.first().periodicityInfo?.isEqualTo(periodInDays, TimeUnit.DAYS) == false
            ) {
                workManager.updateAutoBackup(workInfos, periodInDays)
                if (execute) {
                    runOnIODispatcher { createBackup() }
                }
            }
        }
    }

    private fun checkUpdateAutoBackupOnSave(backupFolderBefore: String?, backupFolder: String) {
        if (preferences.backupOnSave.value && folderChanged(backupFolderBefore, backupFolder)) {
            runOnIODispatcher {
                val password = preferences.backupPasswordOrNull() ?: return@runOnIODispatcher
                autoBackupOnSave(backupFolder, password, null)
            }
        }
    }

    private fun checkUpdateAutoRemoveOldDeletedNotes(days: Int) {
        val workManager = getWorkManagerSafe() ?: return
        if (days > 0) {
            workManager.scheduleAutoRemoveOldDeletedNotes(this)
        } else {
            workManager.cancelAutoRemoveOldDeletedNotes()
        }
    }

    private fun getWorkManagerSafe(): WorkManager? {
        return try {
            WorkManager.getInstance(this)
        } catch (e: Exception) {
            // TODO: Happens when ErrorActivity is launched
            null
        }
    }

    private fun <T> runOnIODispatcher(block: suspend CoroutineScope.() -> T) {
        MainScope().launch { withContext(Dispatchers.IO, block) }
    }

    override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) {
        activity.setEnabledSecureFlag(preferences.secureFlag.value)
    }

    override fun onActivityStarted(activity: Activity) {
        if (!syncInProcess) return
        handler.removeCallbacks(toBackground)
        if (++startedActivities == 1) SyncManager.get(this).setForeground(true)
    }

    override fun onActivityResumed(activity: Activity) {}

    override fun onActivityPaused(activity: Activity) {}

    override fun onActivityStopped(activity: Activity) {
        if (!syncInProcess) return
        if (--startedActivities == 0) handler.postDelayed(toBackground, 1_000L)
    }

    override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) {}

    override fun onActivityDestroyed(activity: Activity) {}

    companion object {
        const val TAG = "NotallyXApplication"
        const val AUTO_REMOVE_DELETED_NOTES = "com.philkes.notallyx.AutoRemoveDeletedNotes"

        fun isTestRunner(): Boolean {
            return Build.FINGERPRINT.equals("robolectric", ignoreCase = true)
        }
    }
}

fun WorkManager.scheduleAutoRemoveOldDeletedNotes(context: ContextWrapper) {
    Log.d(TAG, "Scheduling auto removal of old deleted notes")
    val request =
        PeriodicWorkRequest.Builder(AutoRemoveDeletedNotesWorker::class.java, 1, TimeUnit.DAYS)
            .build()
    try {
        enqueueUniquePeriodicWork(
            AUTO_REMOVE_DELETED_NOTES,
            ExistingPeriodicWorkPolicy.KEEP,
            request,
        )
    } catch (e: IllegalStateException) {
        // only happens in Unit-Tests
        context.log(TAG, "Scheduling auto removal of old deleted notes failed", throwable = e)
    }
}

fun WorkManager.cancelAutoRemoveOldDeletedNotes() {
    Log.d(TAG, "Cancelling auto removal of old deleted notes")
    cancelUniqueWork(AUTO_REMOVE_DELETED_NOTES)
}
