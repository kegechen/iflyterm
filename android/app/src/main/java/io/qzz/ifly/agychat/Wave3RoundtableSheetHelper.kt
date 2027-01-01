package io.qzz.ifly.agychat

import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.InsetDrawable
import android.graphics.drawable.RippleDrawable
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.widget.CheckBox
import android.widget.HorizontalScrollView
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import com.google.android.material.bottomsheet.BottomSheetDialog
import com.google.android.material.button.MaterialButton
import io.qzz.ifly.agychat.data.AgyTabSummary
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Wave 3 W3-C: Controlled Multi-Model Single-Room Roundtable UI (`CollabRoundtable v1`).
 *
 * Aligns 1:1 with `v1_2_0_wave3_contracts.md` §2 & `v1_2_0_wave3_ui_design.md` §4:
 * - Zero new top-level tabs; non-roundtable sessions have 0 layout footprint.
 * - Create sheet: 2..5 live seats (Morandi role colors), `max_rounds` 1..3 (default 2), `review` / `brainstorm`.
 * - Room sheet: 32dp top seat strip + `第 k/N 轮` + `总结共识` + 44dp solid red `暂停全员` (optional `send_ctrl_c`)
 *   + 3dp left Morandi voice bars + live aggregate thinking bar + structured `summary_card` (deduping `kind=="summary"`).
 */
object Wave3RoundtableSheetHelper {

    private fun boxBg(dp: Float, fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 10f): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusDp * dp
            setColor(fill)
            if (stroke != Color.TRANSPARENT) {
                setStroke((1 * dp).toInt().coerceAtLeast(1), stroke)
            }
        }

    private fun rippleBg(ctx: Context, dp: Float, fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 10f): RippleDrawable {
        val content = boxBg(dp, fill, stroke, radiusDp)
        val mask = boxBg(dp, Color.WHITE, Color.TRANSPARENT, radiusDp)
        val rc = ContextCompat.getColor(ctx, R.color.fed_ripple_blue)
        return RippleDrawable(ColorStateList.valueOf(rc), content, mask)
    }

    fun showRoundtableHubSheet(
        activity: Activity,
        scope: CoroutineScope,
        activeTabs: List<AgyTabSummary>,
        onAdoptConsensus: ((String) -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val activeHost = app.getActiveHost() ?: return null
        val reqTag = HostTag(activeHost.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false

        var closed = false
        var loadJob: Job? = null
        sheet.setOnDismissListener {
            closed = true
            loadJob?.cancel()
        }

        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (10 * dp).toInt())
        }
        val titleCol = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        titleCol.addView(TextView(activity).apply {
            text = "多模型圆桌讨论"
            textSize = 17f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
        })
        titleCol.addView(TextView(activity).apply {
            text = "单聊天室多模型协同评审（2~5 席 · 最多 3 轮 · 随时急停）"
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        })
        val btnClose = TextView(activity).apply {
            text = "✕"
            textSize = 15f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            gravity = Gravity.CENTER
            minWidth = (48 * dp).toInt()
            minHeight = (48 * dp).toInt()
            contentDescription = "关闭"
            background = rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 10f)
            isClickable = true
            isFocusable = true
            setOnClickListener { sheet.dismiss() }
        }
        headerRow.addView(titleCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
        headerRow.addView(btnClose)
        root.addView(headerRow)

        val btnNew = MaterialButton(activity).apply {
            text = "发起新圆桌讨论"
            textSize = 13.5f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setIconResource(R.drawable.ic_roundtable)
            iconSize = (18 * dp).toInt()
            iconPadding = (8 * dp).toInt()
            setOnClickListener {
                sheet.dismiss()
                showCreateRoundtableSheet(activity, scope, activeTabs, onAdoptConsensus)
            }
        }
        root.addView(
            btnNew,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (10 * dp).toInt()
            }
        )

        val listBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        listBox.addView(TextView(activity).apply {
            text = "正在加载圆桌列表…"
            textSize = 13f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
            setPadding((4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt())
        })
        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.56f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(listBox)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        sheet.setContentView(root)
        if (!ThemeHelper.safeShowSheet(activity, sheet)) return null

        loadJob = scope.launch {
            try {
                val items = withContext(Dispatchers.IO) { app.api.listRoundtables(activeOnly = false, limit = 20, hostTag = reqTag) }
                if (closed || activity.isFinishing || activity.isDestroyed || app.currentHostEpoch() != reqTag.epoch) return@launch
                listBox.removeAllViews()
                if (items.isEmpty()) {
                    listBox.addView(TextView(activity).apply {
                        text = "暂无圆桌记录。点击上方按钮挑选 2~5 个活跃会话发起受控多模型评审。"
                        textSize = 13f
                        setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                        setLineSpacing(0f, 1.32f)
                        setPadding((6 * dp).toInt(), (12 * dp).toInt(), (6 * dp).toInt(), (12 * dp).toInt())
                    })
                    return@launch
                }
                val cardBg = ContextCompat.getColor(activity, R.color.bg_card)
                val border = ContextCompat.getColor(activity, R.color.border_subtle)
                val primaryFg = ContextCompat.getColor(activity, R.color.text_primary)
                val secFg = ContextCompat.getColor(activity, R.color.text_secondary)
                for (rt in items) {
                    val card = LinearLayout(activity).apply {
                        orientation = LinearLayout.VERTICAL
                        background = rippleBg(activity, dp, cardBg, border, 12f)
                        setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                        isClickable = true
                        isFocusable = true
                        setOnClickListener {
                            sheet.dismiss()
                            showRoundtableRoomSheet(activity, scope, rt, onAdoptConsensus)
                        }
                    }
                    val top = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    val (stLabel, stFg, stBg) = roundtableStatusVisual(rt.status, night)
                    top.addView(
                        TextView(activity).apply {
                            text = rt.topic.ifBlank { rt.roundtableId }
                            textSize = 14f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(primaryFg)
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.END
                        },
                        LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() }
                    )
                    top.addView(TextView(activity).apply {
                        text = stLabel
                        textSize = 11f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(stFg)
                        background = boxBg(dp, stBg, Color.TRANSPARENT, 999f)
                        setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
                    })
                    card.addView(top)
                    val seatNames = rt.seats.joinToString(" · ") { s ->
                        val label = s.alias.ifBlank { s.roleBadge.ifBlank { s.shortCode } }
                        if (label.startsWith("@") || label.startsWith("#")) label else "@$label"
                    }
                    card.addView(TextView(activity).apply {
                        text = "第 ${rt.currentRound}/${rt.maxRounds} 轮 · ${rt.seats.size} 席 · $seatNames"
                        textSize = 12f
                        setTextColor(secFg)
                        maxLines = 1
                        ellipsize = TextUtils.TruncateAt.END
                        setPadding(0, (4 * dp).toInt(), 0, 0)
                    })
                    listBox.addView(
                        card,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (8 * dp).toInt()
                        }
                    )
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                if (!closed && !activity.isFinishing && !activity.isDestroyed && t !is HostSwitchingException) {
                    listBox.removeAllViews()
                    listBox.addView(TextView(activity).apply {
                        text = "加载圆桌列表失败：${t.message}"
                        textSize = 12.5f
                        setTextColor(ContextCompat.getColor(activity, R.color.status_red_text))
                        setPadding((6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt())
                    })
                }
            }
        }
        return sheet
    }

    fun showCreateRoundtableSheet(
        activity: Activity,
        scope: CoroutineScope,
        activeTabs: List<AgyTabSummary>,
        onAdoptConsensus: ((String) -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val activeHost = app.getActiveHost() ?: return null
        val reqTag = HostTag(activeHost.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false

        var closed = false
        var createJob: Job? = null
        sheet.setOnDismissListener {
            closed = true
            createJob?.cancel()
        }

        root.addView(ThemeHelper.createSheetHeader(activity, "发起多模型圆桌讨论", "勾选 2~5 个活跃会话参与受控只读评审或头脑风暴"))

        val body = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        body.addView(ThemeHelper.createFieldLabel(activity, "讨论议题"))
        val etTopic = ThemeHelper.createStyledEditText(activity, "例如：评审新版本语音审批状态机是否存在边界风险", "").apply {
            minLines = 2
            maxLines = 4
            gravity = Gravity.TOP or Gravity.START
            isSingleLine = false
        }
        body.addView(etTopic, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = (10 * dp).toInt()
        })

        // Mode & max_rounds selector row
        var selectedMode = "review"
        var selectedMaxRounds = Wave3AndroidLogic.ROUNDTABLE_DEFAULT_ROUNDS
        val configRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val modeViews = mutableListOf<Pair<String, TextView>>()
        val roundViews = mutableListOf<Pair<Int, TextView>>()
        val insetV = (5 * dp).toInt()
        val accentBlue = ContextCompat.getColor(activity, R.color.accent_blue)
        val accentBlueText = ContextCompat.getColor(activity, R.color.accent_blue_text)
        val pillBg = ContextCompat.getColor(activity, R.color.bg_badge)
        val borderSubtle = ContextCompat.getColor(activity, R.color.border_subtle)
        val textSec = ContextCompat.getColor(activity, R.color.text_secondary)

        fun refreshConfigPills() {
            for ((m, tv) in modeViews) {
                val act = m == selectedMode
                tv.setTextColor(if (act) Color.WHITE else textSec)
                tv.background = InsetDrawable(
                    rippleBg(activity, dp, if (act) accentBlue else pillBg, if (act) Color.TRANSPARENT else borderSubtle, 999f),
                    0, insetV, 0, insetV
                )
                tv.setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            }
            for ((r, tv) in roundViews) {
                val act = r == selectedMaxRounds
                tv.setTextColor(if (act) Color.WHITE else textSec)
                tv.background = InsetDrawable(
                    rippleBg(activity, dp, if (act) accentBlue else pillBg, if (act) Color.TRANSPARENT else borderSubtle, 999f),
                    0, insetV, 0, insetV
                )
                tv.setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            }
        }
        for ((mKey, mLabel) in listOf("review" to "只读评审", "brainstorm" to "头脑风暴")) {
            val tv = TextView(activity).apply {
                text = mLabel
                textSize = 12f
                maxLines = 1
                setTypeface(null, Typeface.BOLD)
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    selectedMode = mKey
                    refreshConfigPills()
                }
            }
            modeViews.add(mKey to tv)
            configRow.addView(tv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginEnd = (6 * dp).toInt()
            })
        }
        for (r in 1..3) {
            val tv = TextView(activity).apply {
                text = "${r} 轮"
                textSize = 12f
                maxLines = 1
                setTypeface(null, Typeface.BOLD)
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                isClickable = true
                isFocusable = true
                setOnClickListener {
                    selectedMaxRounds = r
                    refreshConfigPills()
                }
            }
            roundViews.add(r to tv)
            configRow.addView(tv, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                marginStart = (4 * dp).toInt()
            })
        }
        refreshConfigPills()
        val configScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength((14 * dp).toInt())
            addView(configRow)
        }
        body.addView(ThemeHelper.createFieldLabel(activity, "讨论模式与轮次硬上限（最多 3 轮）"))
        body.addView(configScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = (8 * dp).toInt()
        })

        // Seat multi-selector from live agy tabs
        val liveAgyTabs = activeTabs.filter { it.hasAgy && it.wtPid > 0L }
        val selectedSelectors = LinkedHashSet<String>()
        body.addView(ThemeHelper.createFieldLabel(activity, "参与席位（勾选 2~5 个活跃会话）"))
        val seatsBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val darkInk = Color.parseColor("#0F172A")

        if (liveAgyTabs.size < 2) {
            seatsBox.addView(TextView(activity).apply {
                text = "当前活跃 AI 会话不足 2 个（现有 ${liveAgyTabs.size} 个）。请先在电脑或手机启动至少 2 个 AI 会话。"
                textSize = 12.5f
                setTextColor(ContextCompat.getColor(activity, R.color.status_amber_text))
                setLineSpacing(0f, 1.3f)
                setPadding((4 * dp).toInt(), (6 * dp).toInt(), (4 * dp).toInt(), (6 * dp).toInt())
            })
        } else {
            val seatRows = mutableListOf<Triple<String, LinearLayout, TextView>>()
            fun refreshSeatSelection() {
                for ((sel, row, checkTv) in seatRows) {
                    val chosen = selectedSelectors.contains(sel)
                    row.background = rippleBg(
                        activity,
                        dp,
                        if (chosen) ContextCompat.getColor(activity, R.color.bg_option_selected) else ContextCompat.getColor(activity, R.color.bg_card),
                        if (chosen) accentBlueText else borderSubtle,
                        10f
                    )
                    checkTv.text = if (chosen) "✓\uFE0E 已选" else "选择"
                    checkTv.setTextColor(if (chosen) accentBlueText else textSec)
                }
            }
            for (tab in liveAgyTabs) {
                val shortCode = UiFormatHelper.shortSessionCode(tab.conversationId)
                val selector = when {
                    tab.alias.isNotBlank() -> "@${tab.alias.trim()}"
                    shortCode.isNotBlank() -> shortCode
                    else -> "pid:${tab.wtPid}"
                }
                val row = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = (48 * dp).toInt()
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                }
                val roleObj = tab.role
                if (roleObj != null && roleObj.badge.isNotBlank()) {
                    val rc = UiFormatHelper.resolveRoleColor(activity, roleObj.color)
                    row.addView(TextView(activity).apply {
                        text = roleObj.badge
                        textSize = 11f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(if (night) darkInk else Color.WHITE)
                        background = boxBg(dp, if (night) rc.dot else rc.fg, Color.TRANSPARENT, 999f)
                        setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
                    }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (8 * dp).toInt()
                    })
                }
                val labelText = buildString {
                    append(selector)
                    val titleClean = tab.title.trim()
                    if (titleClean.isNotEmpty()) append(" · ").append(titleClean.take(26))
                }
                row.addView(TextView(activity).apply {
                    text = labelText
                    textSize = 13f
                    setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                    maxLines = 1
                    ellipsize = TextUtils.TruncateAt.END
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
                val checkTv = TextView(activity).apply {
                    text = "选择"
                    textSize = 12f
                    setTypeface(null, Typeface.BOLD)
                }
                row.addView(checkTv)
                row.setOnClickListener {
                    if (selectedSelectors.contains(selector)) {
                        selectedSelectors.remove(selector)
                    } else if (selectedSelectors.size >= Wave3AndroidLogic.ROUNDTABLE_MAX_SEATS) {
                        Toast.makeText(activity, "最多选择 ${Wave3AndroidLogic.ROUNDTABLE_MAX_SEATS} 位席位", Toast.LENGTH_SHORT).show()
                    } else {
                        selectedSelectors.add(selector)
                    }
                    refreshSeatSelection()
                }
                seatRows.add(Triple(selector, row, checkTv))
                seatsBox.addView(row, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (6 * dp).toInt()
                })
            }
            refreshSeatSelection()
        }
        body.addView(seatsBox)

        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.56f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(body)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val footer = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            setPadding(0, (12 * dp).toInt(), 0, 0)
        }
        val btnCancel = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
            text = "取消"
            textSize = 13.5f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
            setOnClickListener { sheet.dismiss() }
        }
        val btnStart = MaterialButton(activity).apply {
            text = "启动圆桌讨论"
            textSize = 13.5f
            minHeight = (48 * dp).toInt()
            insetTop = 0
            insetBottom = 0
        }
        btnStart.setOnClickListener {
            val topic = etTopic.text?.toString().orEmpty().trim()
            val selList = selectedSelectors.toList()
            val validationErr = Wave3AndroidLogic.validateRoundtableCreate(topic, selList, selectedMaxRounds)
            if (validationErr != null) {
                Toast.makeText(activity, validationErr, Toast.LENGTH_SHORT).show()
                return@setOnClickListener
            }
            btnStart.isEnabled = false
            btnStart.text = "发起中…"
            createJob?.cancel()
            createJob = scope.launch {
                try {
                    val created = withContext(Dispatchers.IO) {
                        app.api.createRoundtable(
                            topic = topic,
                            selectors = selList,
                            mode = selectedMode,
                            maxRounds = selectedMaxRounds,
                            autoAdvance = false,
                            roundTimeoutSec = 180,
                            hostTag = reqTag
                        )
                    }
                    if (closed || activity.isFinishing || activity.isDestroyed || app.currentHostEpoch() != reqTag.epoch) return@launch
                    sheet.dismiss()
                    showRoundtableRoomSheet(activity, scope, created, onAdoptConsensus)
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (!closed && !activity.isFinishing && !activity.isDestroyed && t !is HostSwitchingException) {
                        btnStart.isEnabled = true
                        btnStart.text = "启动圆桌讨论"
                        Toast.makeText(activity, "启动圆桌失败：${t.message}", Toast.LENGTH_LONG).show()
                    }
                }
            }
        }
        footer.addView(btnCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
        footer.addView(btnStart, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.3f))
        root.addView(footer)

        sheet.setContentView(root)
        if (!ThemeHelper.safeShowSheet(activity, sheet)) return null
        return sheet
    }

    fun showRoundtableRoomSheet(
        activity: Activity,
        scope: CoroutineScope,
        initial: Wave3AndroidLogic.RoundtableRecord,
        onAdoptConsensus: ((String) -> Unit)? = null
    ): BottomSheetDialog? {
        if (activity.isFinishing || activity.isDestroyed) return null
        val app = AgyChatApp.instance
        val activeHost = app.getActiveHost() ?: return null
        val reqTag = HostTag(activeHost.id, app.currentHostEpoch())
        val dp = activity.resources.displayMetrics.density
        val night = ThemeHelper.isNightMode(activity)
        val (sheet, root) = ThemeHelper.createStyledSheet(activity)
        sheet.behavior.isDraggable = false

        var closed = false
        var currentRt = initial
        var pollJob: Job? = null
        var actionJob: Job? = null

        sheet.setOnDismissListener {
            closed = true
            pollJob?.cancel()
            actionJob?.cancel()
        }

        fun isAlive(): Boolean =
            !closed && !activity.isFinishing && !activity.isDestroyed &&
                app.currentHostEpoch() == reqTag.epoch && app.getActiveHostId() == reqTag.hostId

        // --- Header ---
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 0, 0, (6 * dp).toInt())
        }
        val tvTitle = TextView(activity).apply {
            text = currentRt.topic.ifBlank { "多模型圆桌" }
            textSize = 15.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.END
        }
        val btnClose = TextView(activity).apply {
            text = "✕"
            textSize = 15f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            gravity = Gravity.CENTER
            minWidth = (48 * dp).toInt()
            minHeight = (48 * dp).toInt()
            contentDescription = "关闭"
            background = rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 8f)
            isClickable = true
            isFocusable = true
            setOnClickListener { sheet.dismiss() }
        }
        headerRow.addView(tvTitle, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
        headerRow.addView(btnClose)
        root.addView(headerRow)

        // --- Top Seat Strip + Controls (round pill, converge, 44dp red stop) ---
        val seatStripWrap = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            background = boxBg(
                dp,
                Color.parseColor(if (night) "#121822" else "#F8FAFC"),
                Color.parseColor(if (night) "#243044" else "#E2E8F0"),
                10f
            )
            setPadding((8 * dp).toInt(), (6 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())
        }
        val seatScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength((16 * dp).toInt())
        }
        val seatRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        seatScroll.addView(seatRow)
        seatStripWrap.addView(seatScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        val ctrlRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (4 * dp).toInt(), 0, 0)
        }
        val tvRoundPill = TextView(activity).apply {
            textSize = 11.5f
            maxLines = 1
            fontFeatureSettings = "tnum"
            setTypeface(null, Typeface.BOLD)
            setTextColor(Color.parseColor(if (night) "#A5B4FC" else "#4338CA"))
            background = boxBg(dp, Color.parseColor(if (night) "#246366F1" else "#EEF2FF"), Color.TRANSPARENT, 999f)
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
        }
        val insetV = (4 * dp).toInt()
        val btnNextRound = TextView(activity).apply {
            text = "下一轮"
            textSize = 12f
            maxLines = 1
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(Color.parseColor(if (night) "#A5B4FC" else "#4338CA"))
            background = InsetDrawable(
                rippleBg(activity, dp, Color.parseColor(if (night) "#246366F1" else "#EEF2FF"), Color.TRANSPARENT, 999f),
                0, insetV, 0, insetV
            )
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        val btnConverge = TextView(activity).apply {
            text = "总结共识"
            textSize = 12f
            maxLines = 1
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"))
            background = InsetDrawable(
                rippleBg(activity, dp, Color.parseColor(if (night) "#243B82F6" else "#EFF6FF"), Color.TRANSPARENT, 999f),
                0, insetV, 0, insetV
            )
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        val btnStopAll = TextView(activity).apply {
            text = "暂停全员"
            textSize = 12f
            maxLines = 1
            setTypeface(null, Typeface.BOLD)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            setTextColor(Color.WHITE)
            background = InsetDrawable(
                rippleBg(activity, dp, Color.parseColor("#DC2626"), Color.TRANSPARENT, 999f),
                0, insetV, 0, insetV
            )
            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
            val stopIcon = FedUiHelper.buildTintedIcon(activity, R.drawable.ic_roundtable_stop, Color.WHITE, 13f)
            setCompoundDrawablesRelative(stopIcon, null, null, null)
            compoundDrawablePadding = (4 * dp).toInt()
            isClickable = true
            isFocusable = true
            contentDescription = "立即暂停全员圆桌讨论"
        }
        val ctrlLeftRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        ctrlLeftRow.addView(tvRoundPill, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (6 * dp).toInt() })
        ctrlLeftRow.addView(btnNextRound, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (6 * dp).toInt() })
        ctrlLeftRow.addView(btnConverge, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        val ctrlLeftScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength((14 * dp).toInt())
            addView(ctrlLeftRow)
        }
        ctrlRow.addView(ctrlLeftScroll, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
        ctrlRow.addView(btnStopAll)
        seatStripWrap.addView(ctrlRow)
        root.addView(
            seatStripWrap,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )

        // --- Aggregate Status Strip (shown while RUNNING) ---
        val tvAggregateStatus = TextView(activity).apply {
            textSize = 12f
            fontFeatureSettings = "tnum"
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            background = boxBg(dp, ContextCompat.getColor(activity, R.color.bg_card_tool), Color.TRANSPARENT, 8f)
            setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (6 * dp).toInt())
            visibility = View.GONE
        }
        root.addView(
            tvAggregateStatus,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (8 * dp).toInt()
            }
        )

        // --- Messages & Summary Card Stream ---
        val streamBox = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.56f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(streamBox)
        }
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        lateinit var renderRoom: (Wave3AndroidLogic.RoundtableRecord) -> Unit
        var roomActionInFlight = false
        var roomRenderSeq = 0L

        fun setRoomActionControlsEnabled(enabled: Boolean) {
            btnNextRound.isEnabled = enabled
            btnConverge.isEnabled = enabled
            btnStopAll.isEnabled = enabled
            val alpha = if (enabled) 1f else 0.5f
            btnNextRound.alpha = alpha
            btnConverge.alpha = alpha
            btnStopAll.alpha = alpha
        }

        fun runRoomAction(label: String, block: suspend () -> Wave3AndroidLogic.RoundtableRecord) {
            if (roomActionInFlight) return
            actionJob?.cancel()
            roomActionInFlight = true
            setRoomActionControlsEnabled(false)
            Toast.makeText(activity, label, Toast.LENGTH_SHORT).show()
            actionJob = scope.launch {
                try {
                    val updated = withContext(Dispatchers.IO) { block() }
                    if (!isAlive()) return@launch
                    roomRenderSeq++
                    currentRt = updated
                    renderRoom(updated)
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (isAlive() && t !is HostSwitchingException) {
                        Toast.makeText(activity, "操作失败：${t.message}", Toast.LENGTH_LONG).show()
                    }
                } finally {
                    roomActionInFlight = false
                    if (isAlive()) {
                        setRoomActionControlsEnabled(true)
                        renderRoom(currentRt)
                    }
                }
            }
        }

        renderRoom = { rt ->
            currentRt = rt
            tvTitle.text = rt.topic.ifBlank { rt.roundtableId }

            // Render seat chips
            seatRow.removeAllViews()
            for (seat in rt.seats) {
                val rc = UiFormatHelper.resolveRoleColor(activity, seat.colorSlot)
                val stateMark = when (seat.state) {
                    "replied" -> "✓\uFE0E "
                    "thinking" -> "● "
                    "timed_out" -> "- "
                    "stopped" -> "× "
                    else -> "○ "
                }
                val baseName = seat.alias.ifBlank { seat.roleBadge.ifBlank { seat.shortCode } }
                val hostTag = if (seat.hostHandle.isNotBlank()) "@${seat.hostHandle}" else ""
                val chip = TextView(activity).apply {
                    text = "$stateMark$baseName$hostTag"
                    textSize = 11.5f
                    setTypeface(null, Typeface.BOLD)
                    maxLines = 1
                    setTextColor(rc.fg)
                    background = boxBg(dp, rc.bg, if (seat.state == "thinking") rc.fg else rc.border, 999f)
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                }
                seatRow.addView(chip, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = (6 * dp).toInt()
                })
            }

            // Round & control visibility
            val isRunning = rt.status == "RUNNING"
            tvRoundPill.text = when (rt.status) {
                "CONVERGING" -> "收敛中…"
                "STOPPED" -> "已急停 · ${rt.currentRound}/${rt.maxRounds}"
                "TIMED_OUT" -> "已超时 · ${rt.currentRound}/${rt.maxRounds}"
                "DONE" -> "已收敛 · ${rt.currentRound}/${rt.maxRounds}"
                else -> "第 ${rt.currentRound}/${rt.maxRounds} 轮"
            }
            val anyReplied = rt.seats.any { it.state == "replied" || it.replyCount > 0 }
            btnNextRound.visibility = if (isRunning && rt.currentRound < rt.maxRounds && anyReplied) View.VISIBLE else View.GONE
            btnConverge.visibility = if (anyReplied && rt.status != "CONVERGING" && rt.status != "DONE") View.VISIBLE else View.GONE
            btnStopAll.visibility = if (isRunning) View.VISIBLE else View.GONE

            // Aggregate status strip
            if (isRunning) {
                val thinking = rt.seats.filter { it.state == "thinking" || it.state == "pending" }
                    .joinToString("、") { "@${it.alias.ifBlank { it.shortCode }}" }
                val repliedCount = rt.seats.count { it.state == "replied" }
                val cd = Wave3AndroidLogic.formatRoundtableDeadlineCountdown(rt.roundDeadlineMs, System.currentTimeMillis())
                tvAggregateStatus.text = buildString {
                    if (thinking.isNotEmpty()) append("$thinking 思考中")
                    if (repliedCount > 0) {
                        if (isNotEmpty()) append(" · ")
                        append("$repliedCount 位已回复")
                    }
                    if (cd.isNotEmpty()) {
                        if (isNotEmpty()) append(" · ")
                        append("剩余 $cd")
                    }
                }.ifBlank { "圆桌进行中…" }
                tvAggregateStatus.visibility = View.VISIBLE
            } else {
                tvAggregateStatus.visibility = View.GONE
            }

            // Render messages (deduping kind=="summary" when summary_card is present)
            streamBox.removeAllViews()
            val displayMsgs = Wave3AndroidLogic.filterDisplayMessages(rt.messages, hasSummaryCard = rt.summaryCard != null)
            val cardBg = ContextCompat.getColor(activity, R.color.bg_card)
            val border = ContextCompat.getColor(activity, R.color.border_subtle)
            val primaryFg = ContextCompat.getColor(activity, R.color.text_primary)
            val secFg = ContextCompat.getColor(activity, R.color.text_secondary)
            val mutedFg = ContextCompat.getColor(activity, R.color.text_muted)

            if (displayMsgs.isEmpty() && rt.summaryCard == null) {
                streamBox.addView(TextView(activity).apply {
                    text = "已向 ${rt.seats.size} 位参与者派发本轮议题，等待各席位回复…"
                    textSize = 13f
                    setTextColor(mutedFg)
                    setPadding((6 * dp).toInt(), (14 * dp).toInt(), (6 * dp).toInt(), (14 * dp).toInt())
                })
            }

            for (msg in displayMsgs) {
                if (msg.kind == "system") {
                    streamBox.addView(TextView(activity).apply {
                        text = msg.content
                        textSize = 12f
                        gravity = Gravity.CENTER
                        setTextColor(mutedFg)
                        setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt())
                    })
                    continue
                }
                val rc = UiFormatHelper.resolveRoleColor(activity, msg.colorSlot)
                val cardWrap = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    background = boxBg(dp, cardBg, border, 10f)
                }
                // 3dp left Morandi voice stripe
                val stripe = View(activity).apply {
                    background = boxBg(dp, rc.fg, Color.TRANSPARENT, 3f)
                }
                cardWrap.addView(stripe, LinearLayout.LayoutParams((3 * dp).toInt().coerceAtLeast(3), ViewGroup.LayoutParams.MATCH_PARENT))

                val contentCol = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (10 * dp).toInt())
                }
                val metaRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                val who = msg.alias.ifBlank { msg.roleBadge.ifBlank { msg.seatId } }
                metaRow.addView(TextView(activity).apply {
                    text = who
                    textSize = 11.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(rc.fg)
                    background = boxBg(dp, rc.bg, Color.TRANSPARENT, 999f)
                    setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
                })
                val tagSuffix = buildString {
                    append("  R${msg.round}")
                    if (msg.kind == "rebuttal") append(" · 互评")
                }
                metaRow.addView(TextView(activity).apply {
                    text = tagSuffix
                    textSize = 11f
                    setTextColor(mutedFg)
                })
                contentCol.addView(metaRow)
                contentCol.addView(TextView(activity).apply {
                    text = msg.content
                    textSize = 13.5f
                    setTextColor(primaryFg)
                    setLineSpacing(0f, 1.34f)
                    setTextIsSelectable(true)
                    setPadding(0, (6 * dp).toInt(), 0, 0)
                })
                cardWrap.addView(contentCol, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                streamBox.addView(
                    cardWrap,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )
            }

            // Render structured summary_card
            val sc = rt.summaryCard
            if (sc != null) {
                val sumFill = Color.parseColor(if (night) "#142620" else "#F0FDF4")
                val sumBorder = Color.parseColor(if (night) "#1E4637" else "#BBF7D0")
                val sumHeadFg = Color.parseColor(if (night) "#4ADE80" else "#047857")
                val divBadgeFg = Color.parseColor(if (night) "#FBBF24" else "#92400E")
                val divBadgeBg = Color.parseColor(if (night) "#2B2112" else "#FFFBEB")

                val sumCard = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    background = boxBg(dp, sumFill, sumBorder, 12f)
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
                }
                val headRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                headRow.addView(
                    ImageView(activity).apply {
                        setImageDrawable(FedUiHelper.buildTintedIcon(activity, R.drawable.ic_roundtable, sumHeadFg, 16f))
                        importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                    },
                    LinearLayout.LayoutParams((16 * dp).toInt(), (16 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() }
                )
                val genNote = if (sc.generatedBy == "rule_fallback") " · 规则提取" else ""
                headRow.addView(TextView(activity).apply {
                    text = "圆桌讨论已收敛（共 ${rt.currentRound} 轮 · ${rt.seats.size} 席$genNote）"
                    textSize = 13f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(sumHeadFg)
                })
                sumCard.addView(headRow)

                if (sc.consensus.isNotEmpty()) {
                    sumCard.addView(TextView(activity).apply {
                        text = "已达成共识"
                        textSize = 12f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(sumHeadFg)
                        setPadding(0, (8 * dp).toInt(), 0, (4 * dp).toInt())
                    })
                    sc.consensus.forEachIndexed { idx, line ->
                        sumCard.addView(TextView(activity).apply {
                            text = "${idx + 1}. $line"
                            textSize = 13f
                            setTextColor(primaryFg)
                            setLineSpacing(0f, 1.3f)
                            setPadding(0, (2 * dp).toInt(), 0, (2 * dp).toInt())
                        })
                    }
                }

                if (sc.divergences.isNotEmpty()) {
                    sumCard.addView(TextView(activity).apply {
                        text = "存在分歧"
                        textSize = 11.5f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(divBadgeFg)
                        background = boxBg(dp, divBadgeBg, Color.TRANSPARENT, 999f)
                        setPadding((8 * dp).toInt(), (3 * dp).toInt(), (8 * dp).toInt(), (3 * dp).toInt())
                    }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        topMargin = (8 * dp).toInt()
                        bottomMargin = (4 * dp).toInt()
                    })
                    for (d in sc.divergences) {
                        sumCard.addView(TextView(activity).apply {
                            text = d.point
                            textSize = 13f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(primaryFg)
                            setPadding(0, (2 * dp).toInt(), 0, (2 * dp).toInt())
                        })
                        for (pos in d.positions) {
                            val prc = UiFormatHelper.resolveRoleColor(activity, pos.colorSlot)
                            val ssb = android.text.SpannableStringBuilder().apply {
                                val prefix = "· ${pos.seat}"
                                append(prefix)
                                setSpan(
                                    android.text.style.ForegroundColorSpan(prc.fg),
                                    0,
                                    prefix.length,
                                    android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE
                                )
                                setSpan(
                                    android.text.style.StyleSpan(Typeface.BOLD),
                                    0,
                                    prefix.length,
                                    android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE
                                )
                                append("：${pos.stance}")
                            }
                            sumCard.addView(TextView(activity).apply {
                                text = ssb
                                textSize = 12.5f
                                setTextColor(secFg)
                                setLineSpacing(0f, 1.25f)
                                setPadding((8 * dp).toInt(), (1 * dp).toInt(), 0, (2 * dp).toInt())
                            })
                        }
                    }
                }

                if (sc.decisionsNeeded.isNotEmpty()) {
                    sumCard.addView(TextView(activity).apply {
                        text = "待决策事项"
                        textSize = 12f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(divBadgeFg)
                        setPadding(0, (8 * dp).toInt(), 0, (4 * dp).toInt())
                    })
                    sc.decisionsNeeded.forEachIndexed { idx, line ->
                        sumCard.addView(TextView(activity).apply {
                            text = "${idx + 1}. $line"
                            textSize = 13f
                            setTextColor(primaryFg)
                            setPadding(0, (1 * dp).toInt(), 0, (2 * dp).toInt())
                        })
                    }
                }

                if (sc.recommendedNextAction.isNotBlank()) {
                    sumCard.addView(TextView(activity).apply {
                        text = "建议下一步：${sc.recommendedNextAction}"
                        textSize = 13f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(primaryFg)
                        setPadding(0, (8 * dp).toInt(), 0, (8 * dp).toInt())
                    })
                }

                val btnAdopt = MaterialButton(activity).apply {
                    text = if (onAdoptConsensus != null) "采纳共识并填入输入框" else "复制圆桌共识结论"
                    textSize = 13f
                    minHeight = (44 * dp).toInt()
                    insetTop = 0
                    insetBottom = 0
                    backgroundTintList = ColorStateList.valueOf(Color.parseColor("#047857"))
                    setTextColor(Color.WHITE)
                    setOnClickListener {
                        val adopted = Wave3AndroidLogic.buildAdoptConsensusText(rt)
                        val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("roundtable_consensus", adopted))
                        if (onAdoptConsensus != null) {
                            onAdoptConsensus.invoke(adopted)
                            sheet.dismiss()
                            Toast.makeText(activity, "已将圆桌共识填入输入框", Toast.LENGTH_SHORT).show()
                        } else {
                            Toast.makeText(activity, "已复制圆桌共识结论", Toast.LENGTH_SHORT).show()
                        }
                    }
                }
                sumCard.addView(btnAdopt, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (4 * dp).toInt()
                })
                streamBox.addView(sumCard)
            }
        }

        btnNextRound.setOnClickListener {
            runRoomAction("正在推进至第 ${currentRt.currentRound + 1} 轮…") {
                app.api.advanceRoundtableNext(currentRt.roundtableId, reqTag)
            }
        }
        btnConverge.setOnClickListener {
            runRoomAction("正在收敛圆桌共识…") {
                app.api.convergeRoundtable(currentRt.roundtableId, reqTag)
            }
        }
        btnStopAll.setOnClickListener {
            val cbCtrlC = CheckBox(activity).apply {
                text = "同时向仍在思考的本机席位发送 Ctrl+C"
                textSize = 13f
                setTextColor(ContextCompat.getColor(activity, R.color.text_primary))
                isChecked = false
            }
            val (confirmSheet, confirmRoot) = ThemeHelper.createStyledSheet(activity)
            confirmSheet.behavior.isDraggable = false
            confirmRoot.addView(ThemeHelper.createSheetHeader(activity, "暂停全员圆桌讨论？", "立即停止后续并发派发并清理尚未发出的圆桌排队消息"))
            confirmRoot.addView(cbCtrlC, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            })
            val row = LinearLayout(activity).apply { orientation = LinearLayout.HORIZONTAL }
            val bCancel = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "取消"
                minHeight = (48 * dp).toInt()
                insetTop = 0
                insetBottom = 0
                setOnClickListener { confirmSheet.dismiss() }
            }
            val bStop = MaterialButton(activity).apply {
                text = "确认暂停全员"
                minHeight = (48 * dp).toInt()
                insetTop = 0
                insetBottom = 0
                backgroundTintList = ColorStateList.valueOf(Color.parseColor("#DC2626"))
                setTextColor(Color.WHITE)
                setOnClickListener {
                    val sendCtrlC = cbCtrlC.isChecked
                    confirmSheet.dismiss()
                    runRoomAction("正在暂停全员…") {
                        app.api.stopRoundtable(currentRt.roundtableId, sendCtrlC, reqTag)
                    }
                }
            }
            row.addView(bCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
            row.addView(bStop, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.2f))
            confirmRoot.addView(row)
            confirmSheet.setContentView(confirmRoot)
            ThemeHelper.safeShowSheet(activity, confirmSheet)
        }

        renderRoom(currentRt)
        sheet.setContentView(root)
        if (!ThemeHelper.safeShowSheet(activity, sheet)) return null

        // Light 4s refresh while sheet is open and roundtable is active (strictly stopped on dismiss)
        pollJob = scope.launch {
            while (isActive && isAlive()) {
                if (!roomActionInFlight && actionJob?.isActive != true) {
                    val seqBefore = roomRenderSeq
                    runCatching {
                        val fresh = withContext(Dispatchers.IO) { app.api.getRoundtable(currentRt.roundtableId, reqTag) }
                        if (isAlive() && !roomActionInFlight && roomRenderSeq == seqBefore) {
                            roomRenderSeq++
                            renderRoom(fresh)
                        }
                    }
                }
                if (currentRt.status == "DONE" || currentRt.status == "STOPPED" || currentRt.status == "TIMED_OUT") {
                    break
                }
                delay(4_000L)
            }
        }
        return sheet
    }

    private fun roundtableStatusVisual(status: String, night: Boolean): Triple<String, Int, Int> = when (status) {
        "RUNNING" -> Triple(
            "进行中",
            Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
            Color.parseColor(if (night) "#246366F1" else "#EEF2FF")
        )
        "CONVERGING" -> Triple(
            "收敛中",
            Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
            Color.parseColor(if (night) "#243B82F6" else "#EFF6FF")
        )
        "DONE" -> Triple(
            "已收敛",
            Color.parseColor(if (night) "#4ADE80" else "#166534"),
            Color.parseColor(if (night) "#2422C55E" else "#F0FDF4")
        )
        "STOPPED" -> Triple(
            "已急停",
            Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"),
            Color.parseColor(if (night) "#29EF4444" else "#FEF2F2")
        )
        else -> Triple(
            "已超时",
            Color.parseColor(if (night) "#FBBF24" else "#92400E"),
            Color.parseColor(if (night) "#24F59E0B" else "#FFFBEB")
        )
    }
}
