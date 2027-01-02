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
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.content.ContextCompat
import androidx.core.view.ViewCompat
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
 * Roundtable 2.0 (Group-Chat Multi-Model Meeting Room) Android UI.
 *
 * Aligns 1:1 with `roundtable_v2_arch.md` & `roundtable_v2_ui_design.md`:
 * - Hub & Create sheets (default `auto_advance = true`, `auto_converge = true`).
 * - Group-chat Room sheet:
 *   - Row 1: Topic title(N) + 5-state `round_phase` semantic badge.
 *   - Row 2: Horizontal Morandi color-avatar member strip (7-state live dots, tap to insert `@member`).
 *   - Group bubble timeline: 32dp avatars + wrap-safe member header + 5-state stance badges +
 *     reply quote bar + structured debate sections (with plain-text fallback) + live thinking/queued
 *     placeholder bubbles + red failed/timed-out bubbles with `重试此席` + right-aligned user interject bubbles.
 *   - 3-section Conclusion Card: 1) 达成共识, 2) 保留意见与分歧 (by seat), 3) 待你决策 +
 *     `就分歧再聊一轮` / `采纳共识并执行` / `复制结论`.
 *   - Bottom group interject composer + compact control bar (`提前总结` / `再聊一轮` / `停止`) with
 *     anti-409 auto-downgrade during `RUNNING` and 6-round / 4-interject cap notice.
 * - Real-time WS `roundtable_updated` (`event_seq` monotonic dedup) + 4s fallback polling + 1s timer tick.
 * - Strict hygiene: MenuBackStack / `ThemeHelper.safeShowSheet`, `isDraggable = false`,
 *   `applyBottomSheetInsets`, HostTag isolation, 0 bare `.show()`, 0 bare emojis, WCAG 2.1 AA, 360dp@1.3x zero clip.
 */
object Wave3RoundtableSheetHelper {

    private const val LONG_BUBBLE_COLLAPSE_THRESHOLD = 520

    private fun boxBg(dp: Float, fill: Int, stroke: Int = Color.TRANSPARENT, radiusDp: Float = 10f): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = radiusDp * dp
            setColor(fill)
            if (stroke != Color.TRANSPARENT) {
                setStroke((1 * dp).toInt().coerceAtLeast(1), stroke)
            }
        }

    private fun asymBoxBg(
        dp: Float,
        fill: Int,
        stroke: Int,
        tlDp: Float,
        trDp: Float,
        brDp: Float,
        blDp: Float
    ): GradientDrawable = GradientDrawable().apply {
        shape = GradientDrawable.RECTANGLE
        cornerRadii = floatArrayOf(
            tlDp * dp, tlDp * dp,
            trDp * dp, trDp * dp,
            brDp * dp, brDp * dp,
            blDp * dp, blDp * dp
        )
        setColor(fill)
        if (stroke != Color.TRANSPARENT) {
            setStroke((1 * dp).toInt().coerceAtLeast(1), stroke)
        }
    }

    private fun asymRippleBg(
        ctx: Context,
        dp: Float,
        fill: Int,
        stroke: Int,
        tlDp: Float,
        trDp: Float,
        brDp: Float,
        blDp: Float,
        rippleColorRes: Int = R.color.fed_ripple_blue
    ): RippleDrawable {
        val content = asymBoxBg(dp, fill, stroke, tlDp, trDp, brDp, blDp)
        val mask = asymBoxBg(dp, Color.WHITE, Color.TRANSPARENT, tlDp, trDp, brDp, blDp)
        val rc = ContextCompat.getColor(ctx, rippleColorRes)
        return RippleDrawable(ColorStateList.valueOf(rc), content, mask)
    }

    private fun circleBg(dp: Float, fill: Int, stroke: Int = Color.TRANSPARENT, strokeDp: Float = 1f): GradientDrawable =
        GradientDrawable().apply {
            shape = GradientDrawable.OVAL
            setColor(fill)
            if (stroke != Color.TRANSPARENT) {
                setStroke((strokeDp * dp).toInt().coerceAtLeast(1), stroke)
            }
        }

    private fun rippleBg(
        ctx: Context,
        dp: Float,
        fill: Int,
        stroke: Int = Color.TRANSPARENT,
        radiusDp: Float = 10f,
        rippleColorRes: Int = R.color.fed_ripple_blue
    ): RippleDrawable {
        val content = boxBg(dp, fill, stroke, radiusDp)
        val mask = boxBg(dp, Color.WHITE, Color.TRANSPARENT, radiusDp)
        val rc = ContextCompat.getColor(ctx, rippleColorRes)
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
            text = "群聊式多模型圆桌会议室（2~5 席 · 自动互评收敛 · 随时插话）"
            textSize = 12f
            setTextColor(ContextCompat.getColor(activity, R.color.text_muted))
        })
        val btnClose = TextView(activity).apply {
            text = "✕\uFE0E"
            textSize = 15f
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            gravity = Gravity.CENTER
            minWidth = (48 * dp).toInt()
            minHeight = (48 * dp).toInt()
            contentDescription = "关闭"
            background = rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 10f)
            isClickable = true
            isFocusable = true
            setOnClickListener { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
        }
        if (GlobalMoreSheetHelper.willHaveBackParent(activity, "rt_hub")) {
            headerRow.addView(
                ThemeHelper.createHeaderBackButton(activity) { GlobalMoreSheetHelper.navigateBack(activity) },
                LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()).apply {
                    marginStart = (-10 * dp).toInt()
                    marginEnd = (4 * dp).toInt()
                }
            )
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
        ThemeHelper.applyBottomSheetInsets(root, scrollView = scroll)
        root.addView(scroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))

        sheet.setContentView(root)
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "rt_hub",
                dialog = sheet,
                reopenSelf = { showRoundtableHubSheet(activity, scope, activeTabs, onAdoptConsensus) }
            )
        ) return null

        loadJob = scope.launch {
            try {
                val items = withContext(Dispatchers.IO) { app.api.listRoundtables(activeOnly = false, limit = 20, hostTag = reqTag) }
                if (closed || activity.isFinishing || activity.isDestroyed || app.currentHostEpoch() != reqTag.epoch || app.getActiveHostId() != reqTag.hostId) return@launch
                listBox.removeAllViews()
                if (items.isEmpty()) {
                    listBox.addView(TextView(activity).apply {
                        text = "暂无圆桌记录。点击上方按钮挑选 2~5 个活跃会话发起多模型群聊讨论。"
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
                            showRoundtableRoomSheet(activity, scope, rt, onAdoptConsensus)
                        }
                    }
                    val top = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.CENTER_VERTICAL
                    }
                    val (stLabel, stFg, stBg) = phaseVisual(rt, night)
                    top.addView(
                        TextView(activity).apply {
                            text = "${rt.topic.ifBlank { rt.roundtableId }} (${rt.seats.size})"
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
                    val seatNames = rt.seats.joinToString(" · ") { RoundtableV2Logic.seatDisplayName(it) }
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

        val showBack = GlobalMoreSheetHelper.willHaveBackParent(activity, "rt_create")
        root.addView(
            ThemeHelper.createSheetHeader(
                context = activity,
                title = "发起多模型圆桌讨论",
                subtitle = "拉起 2~5 个活跃会话群聊议事，默认自动互评并收敛三段结论",
                onBack = if (showBack) { { GlobalMoreSheetHelper.navigateBack(activity) } } else null,
                onClose = { GlobalMoreSheetHelper.dismissAllMenuSheets(activity) }
            )
        )

        val body = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
        body.addView(ThemeHelper.createFieldLabel(activity, "讨论议题"))
        val etTopic = ThemeHelper.createStyledEditText(activity, "例如：支付回调幂等与并发锁方案评估", "").apply {
            minLines = 2
            maxLines = 4
            gravity = Gravity.TOP or Gravity.START
            isSingleLine = false
        }
        body.addView(etTopic, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = (10 * dp).toInt()
        })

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
        body.addView(ThemeHelper.createFieldLabel(activity, "讨论模式与自动轮次（默认 2 轮自动互评收敛）"))
        body.addView(configScroll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = (8 * dp).toInt()
        })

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

        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.52f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(body)
        }
        ThemeHelper.applyBottomSheetInsets(root, scrollView = scroll, imeScrollReserveDp = 240f)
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
            setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
            setOnClickListener {
                if (GlobalMoreSheetHelper.canGoBack(activity)) {
                    GlobalMoreSheetHelper.navigateBack(activity)
                } else {
                    GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                }
            }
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
                            autoAdvance = true,
                            autoConverge = true,
                            roundTimeoutSec = 180,
                            hostTag = reqTag
                        )
                    }
                    if (closed || activity.isFinishing || activity.isDestroyed ||
                        app.currentHostEpoch() != reqTag.epoch || app.getActiveHostId() != reqTag.hostId
                    ) {
                        return@launch
                    }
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
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "rt_create",
                dialog = sheet,
                reopenSelf = { showCreateRoundtableSheet(activity, scope, activeTabs, onAdoptConsensus) }
            )
        ) return null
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
        // Tighter horizontal padding for spacious 360dp group chat stream (keep 18dp bottom consistent with createStyledSheet)
        val hPad = (12 * dp).toInt()
        root.setPadding(hPad, (8 * dp).toInt(), hPad, (18 * dp).toInt())

        var closed = false
        var currentRt = initial
        var pollJob: Job? = null
        var tickerJob: Job? = null
        var actionJob: Job? = null
        var refreshJob: Job? = null
        val gapBackfill = RoundtableV2Logic.GapBackfillController()
        var roomActionInFlight = false
        var roomRenderSeq = 0L
        var roundStartClientMs = if (initial.updatedAtMs > 0L) initial.updatedAtMs else System.currentTimeMillis()
        var lastKnownRound = initial.currentRound
        var userScrolledUp = false
        val expandedMsgIds = HashSet<String>()
        val liveThinkingTimers = mutableListOf<Pair<TextView, String>>()

        fun isAlive(): Boolean =
            !closed && !activity.isFinishing && !activity.isDestroyed &&
                app.currentHostEpoch() == reqTag.epoch && app.getActiveHostId() == reqTag.hostId

        val primaryFg = ContextCompat.getColor(activity, R.color.text_primary)
        val secFg = ContextCompat.getColor(activity, R.color.text_secondary)
        val mutedFg = ContextCompat.getColor(activity, R.color.text_muted)
        val surfaceBg = ContextCompat.getColor(activity, R.color.bg_surface)
        val cardBg = ContextCompat.getColor(activity, R.color.bg_card)
        val subtleBg = ContextCompat.getColor(activity, R.color.bg_card_tool)
        val borderSubtle = ContextCompat.getColor(activity, R.color.border_subtle)
        val accentBlue = ContextCompat.getColor(activity, R.color.accent_blue)
        val accentBlueText = ContextCompat.getColor(activity, R.color.accent_blue_text)

        // --- Row 1: Group Title(N) + Phase Semantic Pill (48dp) ---
        val headerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            minimumHeight = (48 * dp).toInt()
        }
        val btnBack = FrameLayout(activity).apply {
            minimumWidth = (48 * dp).toInt()
            minimumHeight = (48 * dp).toInt()
            contentDescription = "返回上一级"
            background = rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 10f)
            isClickable = true
            isFocusable = true
            setOnClickListener {
                if (GlobalMoreSheetHelper.canGoBack(activity)) {
                    GlobalMoreSheetHelper.navigateBack(activity)
                } else {
                    GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                }
            }
            addView(
                ImageView(activity).apply {
                    setImageDrawable(FedUiHelper.buildTintedIcon(activity, R.drawable.ic_arrow_back, primaryFg, 20f))
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                },
                FrameLayout.LayoutParams((20 * dp).toInt(), (20 * dp).toInt(), Gravity.CENTER)
            )
        }
        val tvTitle = TextView(activity).apply {
            textSize = 15f
            setTypeface(null, Typeface.BOLD)
            setTextColor(primaryFg)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val tvPhasePill = TextView(activity).apply {
            textSize = 11f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setPadding((9 * dp).toInt(), (4 * dp).toInt(), (9 * dp).toInt(), (4 * dp).toInt())
        }
        headerRow.addView(btnBack, LinearLayout.LayoutParams((48 * dp).toInt(), (48 * dp).toInt()))
        headerRow.addView(
            tvTitle,
            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                marginStart = (2 * dp).toInt()
                marginEnd = (6 * dp).toInt()
            }
        )
        headerRow.addView(tvPhasePill, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        root.addView(headerRow)

        // --- Row 2: Horizontal Morandi Avatar Member Strip (44dp, 16dp fading edge) ---
        val seatScroll = HorizontalScrollView(activity).apply {
            isHorizontalScrollBarEnabled = false
            isHorizontalFadingEdgeEnabled = true
            setFadingEdgeLength((16 * dp).toInt())
            overScrollMode = View.OVER_SCROLL_NEVER
        }
        val seatRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        seatScroll.addView(seatRow)
        root.addView(
            seatScroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )
        root.addView(
            View(activity).apply { setBackgroundColor(borderSubtle) },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1)).apply {
                topMargin = (2 * dp).toInt()
                bottomMargin = (4 * dp).toInt()
            }
        )

        // --- Group Chat Message Stream ---
        val streamBox = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            setPadding((2 * dp).toInt(), (4 * dp).toInt(), (2 * dp).toInt(), (8 * dp).toInt())
        }
        val scroll = MaxHeightScrollView(activity, (activity.resources.displayMetrics.heightPixels * 0.56f).toInt()).apply {
            isVerticalScrollBarEnabled = true
            addView(streamBox)
        }
        scroll.setOnScrollChangeListener { v, _, scrollY, _, _ ->
            val childH = streamBox.height
            val nearBottom = (scrollY + v.height) >= (childH - (72 * dp).toInt())
            userScrolledUp = !nearBottom && childH > v.height
        }
        root.addView(
            scroll,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT)
        )

        // --- Bottom Agenda Control Strip (34dp visual, 44dp touch targets) ---
        root.addView(
            View(activity).apply { setBackgroundColor(borderSubtle) },
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (1 * dp).toInt().coerceAtLeast(1)).apply {
                topMargin = (4 * dp).toInt()
            }
        )
        val controlBar = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding((2 * dp).toInt(), (2 * dp).toInt(), (2 * dp).toInt(), 0)
        }
        val statusDot = View(activity)
        val tvControlStatus = TextView(activity).apply {
            textSize = 11.5f
            fontFeatureSettings = "tnum"
            setTextColor(secFg)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val insetV = (6 * dp).toInt()
        fun makeControlChip(label: String, fg: Int, bg: Int, stroke: Int = Color.TRANSPARENT, rippleRes: Int = R.color.fed_ripple_blue): TextView =
            TextView(activity).apply {
                text = label
                textSize = 11.5f
                maxLines = 1
                setTypeface(null, Typeface.BOLD)
                gravity = Gravity.CENTER
                minHeight = (44 * dp).toInt()
                setTextColor(fg)
                background = InsetDrawable(rippleBg(activity, dp, bg, stroke, 999f, rippleRes), 0, insetV, 0, insetV)
                setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                isClickable = true
                isFocusable = true
            }
        val btnConverge = makeControlChip(
            "提前总结",
            Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
            Color.parseColor(if (night) "#172554" else "#EFF6FF"),
            Color.parseColor(if (night) "#3B82F6" else "#BFDBFE")
        )
        val btnNextRound = makeControlChip(
            "再聊一轮",
            Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
            Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF"),
            Color.parseColor(if (night) "#6366F1" else "#C7D2FE")
        )
        val btnStopAll = makeControlChip(
            "停止",
            Color.WHITE,
            Color.parseColor("#DC2626"),
            Color.TRANSPARENT,
            R.color.fed_ripple_red
        ).apply {
            val stopIcon = FedUiHelper.buildTintedIcon(activity, R.drawable.ic_roundtable_stop, Color.WHITE, 12f)
            setCompoundDrawablesRelative(stopIcon, null, null, null)
            compoundDrawablePadding = (4 * dp).toInt()
            contentDescription = "停止圆桌讨论"
        }
        controlBar.addView(statusDot, LinearLayout.LayoutParams((7 * dp).toInt(), (7 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() })
        controlBar.addView(tvControlStatus, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
        controlBar.addView(btnConverge, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        controlBar.addView(btnNextRound, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply { marginEnd = (4 * dp).toInt() })
        controlBar.addView(btnStopAll, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT))
        root.addView(controlBar)

        // --- Cap Warning Banner (when 6 rounds / 4 interjects reached) ---
        val tvCapBanner = TextView(activity).apply {
            textSize = 11.5f
            setTextColor(ContextCompat.getColor(activity, R.color.fed_amber_text))
            background = boxBg(
                dp,
                ContextCompat.getColor(activity, R.color.fed_amber_bg),
                ContextCompat.getColor(activity, R.color.fed_amber_border),
                8f
            )
            setPadding((10 * dp).toInt(), (5 * dp).toInt(), (10 * dp).toInt(), (5 * dp).toInt())
            visibility = View.GONE
        }
        root.addView(
            tvCapBanner,
            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (4 * dp).toInt()
            }
        )

        // --- Bottom Group Chat Interject Composer ---
        val composerRow = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, (2 * dp).toInt(), 0, 0)
        }
        val btnMention = FrameLayout(activity).apply {
            minimumWidth = (44 * dp).toInt()
            minimumHeight = (44 * dp).toInt()
            contentDescription = "点名成员"
            background = rippleBg(activity, dp, subtleBg, borderSubtle, 999f)
            isClickable = true
            isFocusable = true
            addView(
                ImageView(activity).apply {
                    setImageDrawable(FedUiHelper.buildTintedIcon(activity, R.drawable.ic_mention_at, secFg, 18f))
                    importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                },
                FrameLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt(), Gravity.CENTER)
            )
        }
        val etInterject = EditText(activity).apply {
            hint = "在群里插话引导、@成员追问或给出决定…"
            textSize = 13.5f
            setTextColor(primaryFg)
            setHintTextColor(ContextCompat.getColor(activity, R.color.composer_voice_hint))
            background = boxBg(dp, ContextCompat.getColor(activity, R.color.bg_input), borderSubtle, 18f)
            setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
            minHeight = (44 * dp).toInt()
            maxLines = 3
            isSingleLine = false
        }
        val btnSendInterject = TextView(activity).apply {
            text = "发送"
            textSize = 12.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(Color.WHITE)
            gravity = Gravity.CENTER
            minHeight = (44 * dp).toInt()
            minWidth = (56 * dp).toInt()
            maxLines = 1
            background = rippleBg(activity, dp, accentBlue, Color.TRANSPARENT, 999f)
            setPadding((12 * dp).toInt(), (8 * dp).toInt(), (12 * dp).toInt(), (8 * dp).toInt())
            isClickable = true
            isFocusable = true
        }
        composerRow.addView(btnMention, LinearLayout.LayoutParams((44 * dp).toInt(), (44 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() })
        composerRow.addView(etInterject, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() })
        composerRow.addView(btnSendInterject, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, (44 * dp).toInt()))
        root.addView(composerRow)

        ThemeHelper.applyBottomSheetInsets(root, scrollView = scroll, imeScrollReserveDp = 270f)

        lateinit var renderRoom: (Wave3AndroidLogic.RoundtableRecord, Boolean) -> Unit
        lateinit var ensurePollingActive: () -> Unit
        lateinit var scheduleGapBackfill: () -> Unit

        fun insertMemberMention(aliasRaw: String) {
            val clean = aliasRaw.trim().trimStart('@')
            if (clean.isEmpty()) return
            val next = RoundtableV2Logic.insertMentionToken(etInterject.text?.toString().orEmpty(), clean)
            etInterject.setText(next)
            etInterject.setSelection(next.length)
            etInterject.requestFocus()
            Toast.makeText(activity, "已插入 @$clean", Toast.LENGTH_SHORT).show()
        }

        fun updateControlTickerText(rt: Wave3AndroidLogic.RoundtableRecord) {
            val statusUp = rt.status.uppercase()
            val repliedCount = rt.seats.count { RoundtableV2Logic.normalizeSeatState(it.state) == RoundtableV2Logic.SEAT_REPLIED }
            val totalSeats = rt.seats.size
            val nowMs = System.currentTimeMillis()
            val elapsed = RoundtableV2Logic.formatElapsedSeconds(nowMs - roundStartClientMs)
            val countdown = Wave3AndroidLogic.formatRoundtableDeadlineCountdown(rt.roundDeadlineMs, nowMs)
            tvControlStatus.text = when (statusUp) {
                "CONVERGING" -> "正在汇总共识与分歧…"
                "DONE" -> "已收敛 · 可继续插话或采纳"
                "STOPPED" -> "已暂停 · 第 ${rt.currentRound} 轮"
                "TIMED_OUT" -> "部分超时 · $repliedCount/$totalSeats 已发言"
                else -> buildString {
                    append("第 ${rt.currentRound} 轮 · $repliedCount/$totalSeats 已发言")
                    if (countdown.isNotEmpty()) append(" · 剩 $countdown") else append(" · $elapsed")
                }
            }
            for ((tv, prefix) in liveThinkingTimers) {
                tv.text = "$prefix $elapsed"
            }
        }

        fun setControlsEnabled(enabled: Boolean) {
            val policy = RoundtableV2Logic.resolveInterjectPolicy(currentRt)
            btnConverge.isEnabled = enabled
            btnNextRound.isEnabled = enabled
            btnStopAll.isEnabled = enabled
            val alpha = if (enabled) 1f else 0.48f
            btnConverge.alpha = alpha
            btnNextRound.alpha = alpha
            btnStopAll.alpha = alpha
            etInterject.isEnabled = enabled && policy.inputEnabled
            btnSendInterject.isEnabled = enabled && policy.sendEnabled
            btnSendInterject.alpha = if (btnSendInterject.isEnabled) 1f else 0.48f
            btnMention.isEnabled = enabled && policy.inputEnabled
            btnMention.alpha = if (btnMention.isEnabled) 1f else 0.48f
        }

        fun runRoomAction(
            toastLabel: String,
            forceScrollBottom: Boolean = false,
            onSuccess: ((Wave3AndroidLogic.RoundtableRecord) -> Unit)? = null,
            block: suspend () -> Wave3AndroidLogic.RoundtableRecord
        ) {
            if (roomActionInFlight) return
            actionJob?.cancel()
            roomActionInFlight = true
            setControlsEnabled(false)
            if (toastLabel.isNotBlank()) {
                Toast.makeText(activity, toastLabel, Toast.LENGTH_SHORT).show()
            }
            actionJob = scope.launch {
                try {
                    val updated = withContext(Dispatchers.IO) { block() }
                    if (!isAlive()) return@launch
                    val (selected, shouldRender) = RoundtableV2Logic.selectMonotonicRoundtable(currentRt, updated)
                    roomRenderSeq++
                    if (forceScrollBottom) userScrolledUp = false
                    if (shouldRender) {
                        renderRoom(selected, forceScrollBottom)
                    } else {
                        currentRt = selected
                        setControlsEnabled(false)
                    }
                    onSuccess?.invoke(selected)
                    ensurePollingActive()
                } catch (e: CancellationException) {
                    throw e
                } catch (t: Throwable) {
                    if (isAlive() && t !is HostSwitchingException) {
                        Toast.makeText(activity, "操作失败：${t.message}", Toast.LENGTH_LONG).show()
                    }
                } finally {
                    roomActionInFlight = false
                    if (isAlive()) {
                        setControlsEnabled(true)
                        if (gapBackfill.pendingGapBackfill && !gapBackfill.inFlight) {
                            scheduleGapBackfill()
                        }
                    }
                }
            }
        }

        fun triggerInterject(content: String, explicitTargets: List<String>? = null, clearInputOnSuccess: Boolean = false) {
            val clean = content.trim()
            if (clean.isEmpty()) {
                Toast.makeText(activity, "请输入群聊发言内容", Toast.LENGTH_SHORT).show()
                return
            }
            val policy = RoundtableV2Logic.resolveInterjectPolicy(currentRt)
            if (!policy.sendEnabled) {
                Toast.makeText(activity, policy.hintText, Toast.LENGTH_SHORT).show()
                return
            }
            val targets = explicitTargets ?: RoundtableV2Logic.extractTargetSeatsFromInput(clean, currentRt.seats)
            val toastMsg = when {
                !policy.triggerRound -> "正在发送补充…"
                targets.isNotEmpty() -> "正在向 ${targets.joinToString("、") { "@$it" }} 发起追问…"
                else -> "正在发送并开启下一轮…"
            }
            runRoomAction(
                toastLabel = toastMsg,
                forceScrollBottom = true,
                onSuccess = {
                    if (clearInputOnSuccess) etInterject.setText("")
                }
            ) {
                app.api.interjectRoundtable(
                    roundtableId = currentRt.roundtableId,
                    content = clean,
                    targetSeats = targets,
                    triggerRound = policy.triggerRound,
                    autoConverge = policy.autoConverge,
                    hostTag = reqTag
                ).roundtable
            }
        }

        fun buildAvatarBadge(
            alias: String,
            roleBadge: String,
            shortCode: String,
            colorSlot: String,
            sizeDp: Int,
            statusDotColor: Int? = null
        ): View {
            val rc = UiFormatHelper.resolveRoleColor(activity, colorSlot)
            val ch = RoundtableV2Logic.seatAvatarChar(alias, roleBadge, shortCode)
            val box = FrameLayout(activity).apply {
                layoutParams = ViewGroup.LayoutParams((sizeDp * dp).toInt(), (sizeDp * dp).toInt())
            }
            val circle = TextView(activity).apply {
                text = ch
                textSize = if (sizeDp >= 30) 13f else if (sizeDp >= 24) 11f else 9.5f
                setTypeface(null, Typeface.BOLD)
                setTextColor(if (night) Color.parseColor("#0F172A") else Color.WHITE)
                gravity = Gravity.CENTER
                background = circleBg(dp, if (night) rc.dot else rc.fg)
            }
            box.addView(circle, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
            if (statusDotColor != null) {
                val dotSize = (8 * dp).toInt()
                val dot = View(activity).apply {
                    background = circleBg(dp, statusDotColor, surfaceBg, strokeDp = 1.5f)
                }
                box.addView(dot, FrameLayout.LayoutParams(dotSize, dotSize, Gravity.BOTTOM or Gravity.END))
            }
            return box
        }

        renderRoom = { rt, forceScrollBottom ->
            val prevMsgCount = currentRt.messages.size
            val prevHasSummary = currentRt.summaryCard != null
            if (rt.currentRound != lastKnownRound) {
                lastKnownRound = rt.currentRound
                roundStartClientMs = System.currentTimeMillis()
            }
            currentRt = rt
            tvTitle.text = "${rt.topic.ifBlank { rt.roundtableId }} (${rt.seats.size})"

            // Row 1 phase badge
            val (phaseText, phaseFg, phaseBg) = phaseVisual(rt, night)
            tvPhasePill.text = phaseText
            tvPhasePill.setTextColor(phaseFg)
            tvPhasePill.background = boxBg(dp, phaseBg, Color.TRANSPARENT, 999f)

            // Row 2 Morandi member avatar strip (7 states)
            seatRow.removeAllViews()
            val chipInsetV = (4 * dp).toInt()
            for (seat in rt.seats) {
                val st = RoundtableV2Logic.normalizeSeatState(seat.state)
                val rc = UiFormatHelper.resolveRoleColor(activity, seat.colorSlot)
                val dotColor = seatStatusDotColor(st, night)
                val chipFill = when (st) {
                    RoundtableV2Logic.SEAT_THINKING -> Color.parseColor(if (night) "#172554" else "#EFF6FF")
                    RoundtableV2Logic.SEAT_FAILED -> Color.parseColor(if (night) "#2B1416" else "#FEF2F2")
                    else -> rc.bg
                }
                val chipStroke = when (st) {
                    RoundtableV2Logic.SEAT_THINKING -> accentBlueText
                    RoundtableV2Logic.SEAT_FAILED -> Color.parseColor(if (night) "#F87171" else "#DC2626")
                    else -> rc.border
                }
                val chip = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    minimumHeight = (44 * dp).toInt()
                    alpha = if (st == RoundtableV2Logic.SEAT_SKIPPED) 0.55f else 1f
                    background = InsetDrawable(rippleBg(activity, dp, chipFill, chipStroke, 999f), 0, chipInsetV, 0, chipInsetV)
                    setPadding((6 * dp).toInt(), (6 * dp).toInt(), (9 * dp).toInt(), (6 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    contentDescription = "${RoundtableV2Logic.seatDisplayName(seat)} ${RoundtableV2Logic.seatStateLabel(st)}，点击插入提及"
                    setOnClickListener {
                        insertMemberMention(seat.alias.ifBlank { seat.roleBadge.ifBlank { seat.seatId } })
                    }
                }
                chip.addView(
                    buildAvatarBadge(seat.alias, seat.roleBadge, seat.shortCode, seat.colorSlot, 24, dotColor),
                    LinearLayout.LayoutParams((24 * dp).toInt(), (24 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() }
                )
                val nameSuffix = when (st) {
                    RoundtableV2Logic.SEAT_THINKING -> " · 思考中"
                    RoundtableV2Logic.SEAT_QUEUED -> " · 排队中"
                    RoundtableV2Logic.SEAT_FAILED -> " · 失败"
                    RoundtableV2Logic.SEAT_TIMED_OUT -> " · 超时"
                    else -> ""
                }
                chip.addView(TextView(activity).apply {
                    text = "${RoundtableV2Logic.seatDisplayName(seat)}$nameSuffix"
                    textSize = 11.5f
                    setTypeface(null, Typeface.BOLD)
                    maxLines = 1
                    setTextColor(if (st == RoundtableV2Logic.SEAT_FAILED) Color.parseColor(if (night) "#FCA5A5" else "#B91C1C") else primaryFg)
                })
                seatRow.addView(
                    chip,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        marginEnd = (6 * dp).toInt()
                    }
                )
            }

            // Bottom control bar & interject composer policy
            val isRunning = rt.status.equals("RUNNING", ignoreCase = true)
            val isConverging = rt.status.equals("CONVERGING", ignoreCase = true)
            val inFlight = RoundtableV2Logic.hasInFlightSeats(rt)
            val anyReplied = rt.seats.any { RoundtableV2Logic.normalizeSeatState(it.state) == RoundtableV2Logic.SEAT_REPLIED || it.replyCount > 0 }
            val policy = RoundtableV2Logic.resolveInterjectPolicy(rt)

            statusDot.background = circleBg(
                dp,
                when {
                    isRunning -> accentBlue
                    isConverging -> Color.parseColor("#6366F1")
                    rt.status.equals("DONE", ignoreCase = true) -> Color.parseColor(if (night) "#4ADE80" else "#047857")
                    else -> mutedFg
                }
            )
            btnConverge.visibility = if (RoundtableV2Logic.canConvergeRoundtable(rt)) View.VISIBLE else View.GONE
            val canTriggerAnotherRound = !inFlight && !isConverging && anyReplied &&
                rt.currentRound < RoundtableV2Logic.HARD_MAX_ROUNDS &&
                (if (isRunning) rt.currentRound < rt.maxRounds else rt.interjectCount < RoundtableV2Logic.HARD_MAX_INTERJECTS)
            btnNextRound.visibility = if (canTriggerAnotherRound) View.VISIBLE else View.GONE
            btnStopAll.visibility = if (isRunning) View.VISIBLE else View.GONE

            etInterject.hint = policy.hintText
            btnSendInterject.text = policy.buttonLabel
            if (policy.limitBanner.isNotEmpty()) {
                tvCapBanner.text = policy.limitBanner
                tvCapBanner.visibility = View.VISIBLE
            } else {
                tvCapBanner.visibility = View.GONE
            }
            setControlsEnabled(!roomActionInFlight)

            // --- Build Group Chat Timeline ---
            streamBox.removeAllViews()
            liveThinkingTimers.clear()
            val displayMsgs = RoundtableV2Logic.filterGroupTimelineMessages(rt.messages, hasSummaryCard = rt.summaryCard != null)

            if (displayMsgs.isEmpty() && rt.summaryCard == null && !inFlight) {
                streamBox.addView(TextView(activity).apply {
                    text = "已向 ${rt.seats.size} 位成员派发议题，等待群成员发表观点…"
                    textSize = 13f
                    gravity = Gravity.CENTER
                    setTextColor(mutedFg)
                    setPadding((8 * dp).toInt(), (16 * dp).toInt(), (8 * dp).toInt(), (16 * dp).toInt())
                })
            }

            var renderedRoundDivider = 0
            val priorHistory = mutableListOf<Wave3AndroidLogic.RoundtableMessage>()

            for (msg in displayMsgs) {
                val kindLow = msg.kind.lowercase()
                if ((kindLow == "opinion" || kindLow == "rebuttal") && msg.round > renderedRoundDivider) {
                    renderedRoundDivider = msg.round
                    val dividerText = RoundtableV2Logic.roundDividerText(
                        round = msg.round,
                        seatCount = rt.seats.size,
                        isFollowup = msg.round >= 3
                    )
                    streamBox.addView(TextView(activity).apply {
                        text = dividerText
                        textSize = 11.5f
                        gravity = Gravity.CENTER
                        setTextColor(mutedFg)
                        setPadding((10 * dp).toInt(), (6 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    })
                }

                when (kindLow) {
                    "system", "topic" -> {
                        streamBox.addView(TextView(activity).apply {
                            text = if (kindLow == "topic") "议题：${msg.content}" else msg.content
                            textSize = 11.5f
                            gravity = Gravity.CENTER
                            setTextColor(mutedFg)
                            background = boxBg(dp, subtleBg, Color.TRANSPARENT, 999f)
                            setPadding((10 * dp).toInt(), (4 * dp).toInt(), (10 * dp).toInt(), (4 * dp).toInt())
                        }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            gravity = Gravity.CENTER_HORIZONTAL
                            topMargin = (2 * dp).toInt()
                            bottomMargin = (8 * dp).toInt()
                        })
                    }
                    "user_interject" -> {
                        val row = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.END
                        }
                        val bubble = TextView(activity).apply {
                            text = msg.content
                            textSize = 13.5f
                            setTextColor(Color.WHITE)
                            setLineSpacing(0f, 1.32f)
                            setTextIsSelectable(true)
                            background = asymBoxBg(dp, accentBlue, Color.TRANSPARENT, 14f, 4f, 14f, 14f)
                            setPadding((12 * dp).toInt(), (9 * dp).toInt(), (12 * dp).toInt(), (9 * dp).toInt())
                            maxWidth = (activity.resources.displayMetrics.widthPixels * 0.80f).toInt()
                        }
                        row.addView(bubble)
                        streamBox.addView(
                            row,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                bottomMargin = (10 * dp).toInt()
                            }
                        )
                    }
                    else -> {
                        // Left-aligned Group Member Bubble (32dp Morandi Avatar + Wrap Header + Stance Tags + Bubble)
                        val row = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.TOP
                        }
                        row.addView(
                            buildAvatarBadge(msg.alias, msg.roleBadge, msg.seatId, msg.colorSlot, 32),
                            LinearLayout.LayoutParams((32 * dp).toInt(), (32 * dp).toInt()).apply {
                                marginEnd = (8 * dp).toInt()
                                topMargin = (2 * dp).toInt()
                            }
                        )
                        val rightCol = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                        }

                        // Wrap-safe Member Header (Row A: @alias + roleBadge; Row B if needed: stance pills)
                        val nameRow = LinearLayout(activity).apply {
                            orientation = LinearLayout.HORIZONTAL
                            gravity = Gravity.CENTER_VERTICAL
                        }
                        val displayWho = RoundtableV2Logic.messageAuthorDisplayName(msg)
                        nameRow.addView(TextView(activity).apply {
                            text = displayWho
                            textSize = 12.5f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(primaryFg)
                            maxLines = 1
                            ellipsize = TextUtils.TruncateAt.END
                        })
                        if (msg.roleBadge.isNotBlank() && !displayWho.contains(msg.roleBadge)) {
                            nameRow.addView(TextView(activity).apply {
                                text = msg.roleBadge
                                textSize = 10.5f
                                setTextColor(secFg)
                                background = boxBg(dp, subtleBg, borderSubtle, 6f)
                                setPadding((5 * dp).toInt(), (1 * dp).toInt(), (5 * dp).toInt(), (1 * dp).toInt())
                            }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                marginStart = (5 * dp).toInt()
                            })
                        }
                        val stances = RoundtableV2Logic.resolveMessageStances(msg)
                        val fontScale = activity.resources.configuration.fontScale
                        if (stances.size == 1 &&
                            fontScale < 1.2f &&
                            stances[0].label.length <= 5 &&
                            displayWho.length + msg.roleBadge.length <= 10
                        ) {
                            nameRow.addView(
                                buildStancePillView(activity, dp, night, stances[0]),
                                LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                    marginStart = (6 * dp).toInt()
                                }
                            )
                            rightCol.addView(nameRow)
                        } else {
                            rightCol.addView(nameRow)
                            if (stances.isNotEmpty()) {
                                val stanceRow = LinearLayout(activity).apply {
                                    orientation = LinearLayout.HORIZONTAL
                                    gravity = Gravity.CENTER_VERTICAL
                                }
                                for (sb in stances) {
                                    stanceRow.addView(
                                        buildStancePillView(activity, dp, night, sb),
                                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                            marginEnd = (5 * dp).toInt()
                                        }
                                    )
                                }
                                val stanceScroll = HorizontalScrollView(activity).apply {
                                    isHorizontalScrollBarEnabled = false
                                    addView(stanceRow)
                                }
                                rightCol.addView(
                                    stanceScroll,
                                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                        topMargin = (3 * dp).toInt()
                                    }
                                )
                            }
                        }

                        // Bubble Card (radius 4/14/14/14)
                        val bubbleCard = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                            background = asymBoxBg(dp, cardBg, borderSubtle, 4f, 14f, 14f, 14f)
                            setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
                        }

                        // Light reply quote bar (for rebuttals referencing an earlier member)
                        val quote = RoundtableV2Logic.extractReplyQuote(msg, priorHistory)
                        if (quote != null) {
                            val quoteRow = LinearLayout(activity).apply {
                                orientation = LinearLayout.HORIZONTAL
                                background = boxBg(dp, subtleBg, Color.TRANSPARENT, 6f)
                                setPadding((6 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                            }
                            quoteRow.addView(
                                View(activity).apply { setBackgroundColor(mutedFg) },
                                LinearLayout.LayoutParams((2.5f * dp).toInt().coerceAtLeast(2), ViewGroup.LayoutParams.MATCH_PARENT).apply {
                                    marginEnd = (6 * dp).toInt()
                                }
                            )
                            quoteRow.addView(TextView(activity).apply {
                                text = "${quote.targetLabel}：${quote.excerpt}"
                                textSize = 11.5f
                                setTextColor(secFg)
                                maxLines = 1
                                ellipsize = TextUtils.TruncateAt.END
                            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                            bubbleCard.addView(
                                quoteRow,
                                LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                    bottomMargin = (6 * dp).toInt()
                                }
                            )
                        }

                        val sec = msg.structuredSections
                        if (sec != null && !sec.isEmpty) {
                            if (sec.agrees.isNotEmpty()) {
                                appendDebateSectionBlock(
                                    activity, dp, bubbleCard, "认同",
                                    Color.parseColor(if (night) "#6EE7B7" else "#047857"),
                                    Color.parseColor(if (night) "#0D2B22" else "#ECFDF5"),
                                    primaryFg, sec.agrees
                                )
                            }
                            if (sec.disagrees.isNotEmpty()) {
                                appendDebateSectionBlock(
                                    activity, dp, bubbleCard, "反驳 / 保留意见",
                                    Color.parseColor(if (night) "#FCA5A5" else "#B91C1C"),
                                    Color.parseColor(if (night) "#3B1519" else "#FEF2F2"),
                                    primaryFg, sec.disagrees
                                )
                            }
                            if (sec.additions.isNotEmpty()) {
                                appendDebateSectionBlock(
                                    activity, dp, bubbleCard, "补充建议",
                                    Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
                                    Color.parseColor(if (night) "#172554" else "#EFF6FF"),
                                    primaryFg, sec.additions
                                )
                            }
                        } else {
                            // Plain text / legacy fallback with single-owner bidirectional toggle on bubbleCard + nameRow
                            val fullText = msg.content.trim()
                            val isLong = fullText.length > LONG_BUBBLE_COLLAPSE_THRESHOLD
                            val isExpanded = msg.msgId in expandedMsgIds
                            val tvBody = TextView(activity).apply {
                                text = if (isLong && !isExpanded) fullText.take(LONG_BUBBLE_COLLAPSE_THRESHOLD) + "…" else fullText
                                textSize = 13.5f
                                setTextColor(primaryFg)
                                setLineSpacing(0f, 1.34f)
                                setTextIsSelectable(!isLong)
                                if (isLong) {
                                    isClickable = false
                                    isFocusable = false
                                }
                            }
                            bubbleCard.addView(tvBody)
                            if (isLong) {
                                val tvToggle = TextView(activity).apply {
                                    text = if (isExpanded) "收起全文 ▴\uFE0E" else "展开全文（${fullText.length} 字） ▾\uFE0E"
                                    textSize = 12f
                                    setTypeface(null, Typeface.BOLD)
                                    setTextColor(accentBlueText)
                                    gravity = Gravity.CENTER_VERTICAL
                                    minHeight = (36 * dp).toInt()
                                    setPadding(0, (6 * dp).toInt(), (8 * dp).toInt(), (2 * dp).toInt())
                                    isClickable = false
                                    isFocusable = false
                                }
                                bubbleCard.addView(tvToggle)
                                val toggleClick = View.OnClickListener {
                                    if (msg.msgId in expandedMsgIds) {
                                        expandedMsgIds.remove(msg.msgId)
                                    } else {
                                        expandedMsgIds.add(msg.msgId)
                                    }
                                    renderRoom(currentRt, false)
                                }
                                val copyFullLong = View.OnLongClickListener {
                                    val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                                    cm?.setPrimaryClip(ClipData.newPlainText("roundtable_msg", fullText))
                                    Toast.makeText(activity, "已复制该条发言", Toast.LENGTH_SHORT).show()
                                    true
                                }
                                val bubbleStateDesc = if (isExpanded) {
                                    "已展开，点按收起全文，长按复制"
                                } else {
                                    "已折叠，点按展开全文，长按复制"
                                }
                                bubbleCard.background = asymRippleBg(activity, dp, cardBg, borderSubtle, 4f, 14f, 14f, 14f)
                                bubbleCard.setPadding((11 * dp).toInt(), (9 * dp).toInt(), (11 * dp).toInt(), (9 * dp).toInt())
                                bubbleCard.isClickable = true
                                bubbleCard.isFocusable = true
                                bubbleCard.contentDescription = null
                                ViewCompat.setStateDescription(bubbleCard, bubbleStateDesc)
                                bubbleCard.setOnClickListener(toggleClick)
                                bubbleCard.setOnLongClickListener(copyFullLong)

                                val headerStateDesc = if (isExpanded) "已展开，点按收起全文" else "已折叠，点按展开全文"
                                nameRow.background = rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 6f)
                                nameRow.isClickable = true
                                nameRow.isFocusable = true
                                nameRow.contentDescription = null
                                ViewCompat.setStateDescription(nameRow, headerStateDesc)
                                nameRow.setOnClickListener(toggleClick)
                            }
                        }

                        rightCol.addView(
                            bubbleCard,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                topMargin = (4 * dp).toInt()
                            }
                        )
                        row.addView(
                            rightCol,
                            LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply {
                                marginEnd = (16 * dp).toInt()
                            }
                        )
                        streamBox.addView(
                            row,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                bottomMargin = (10 * dp).toInt()
                            }
                        )
                    }
                }
                priorHistory.add(msg)
            }

            // --- Live Thinking / Queued Placeholder Bubbles ---
            if (isRunning) {
                val nowElapsed = RoundtableV2Logic.formatElapsedSeconds(System.currentTimeMillis() - roundStartClientMs)
                for (seat in rt.seats) {
                    val st = RoundtableV2Logic.normalizeSeatState(seat.state)
                    if (!RoundtableV2Logic.isSeatInFlight(st)) continue
                    val row = LinearLayout(activity).apply {
                        orientation = LinearLayout.HORIZONTAL
                        gravity = Gravity.TOP
                    }
                    row.addView(
                        buildAvatarBadge(seat.alias, seat.roleBadge, seat.shortCode, seat.colorSlot, 32, seatStatusDotColor(st, night)),
                        LinearLayout.LayoutParams((32 * dp).toInt(), (32 * dp).toInt()).apply {
                            marginEnd = (8 * dp).toInt()
                            topMargin = (2 * dp).toInt()
                        }
                    )
                    val col = LinearLayout(activity).apply { orientation = LinearLayout.VERTICAL }
                    col.addView(TextView(activity).apply {
                        text = RoundtableV2Logic.seatDisplayName(seat)
                        textSize = 12f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(secFg)
                    })
                    val prefix = when (st) {
                        RoundtableV2Logic.SEAT_QUEUED -> "● 目标会话忙碌，已安全排队等待出队…"
                        RoundtableV2Logic.SEAT_PENDING -> "○ 正在派发本轮议题，等待席位接收…"
                        else -> "••• 正在阅读群内观点并思考…"
                    }
                    val tvLive = TextView(activity).apply {
                        text = "$prefix $nowElapsed"
                        textSize = 12.5f
                        fontFeatureSettings = "tnum"
                        setTextColor(if (st == RoundtableV2Logic.SEAT_QUEUED) ContextCompat.getColor(activity, R.color.fed_amber_text) else accentBlueText)
                        background = asymBoxBg(
                            dp,
                            if (st == RoundtableV2Logic.SEAT_QUEUED) ContextCompat.getColor(activity, R.color.fed_amber_bg) else Color.parseColor(if (night) "#132138" else "#EFF6FF"),
                            if (st == RoundtableV2Logic.SEAT_QUEUED) ContextCompat.getColor(activity, R.color.fed_amber_border) else Color.parseColor(if (night) "#264675" else "#BFDBFE"),
                            4f, 14f, 14f, 14f
                        )
                        setPadding((11 * dp).toInt(), (8 * dp).toInt(), (11 * dp).toInt(), (8 * dp).toInt())
                    }
                    liveThinkingTimers.add(tvLive to prefix)
                    col.addView(
                        tvLive,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = (3 * dp).toInt()
                        }
                    )
                    row.addView(col, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                    streamBox.addView(
                        row,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            bottomMargin = (8 * dp).toInt()
                        }
                    )
                }
            }

            // --- Failed / Timed-Out Seat Bubbles with "重试此席" Button ---
            val failedSeats = rt.seats.filter {
                val st = RoundtableV2Logic.normalizeSeatState(it.state)
                st == RoundtableV2Logic.SEAT_FAILED || st == RoundtableV2Logic.SEAT_TIMED_OUT
            }
            for (seat in failedSeats) {
                val st = RoundtableV2Logic.normalizeSeatState(seat.state)
                val failBg = Color.parseColor(if (night) "#2B1416" else "#FEF2F2")
                val failBorder = Color.parseColor(if (night) "#7F1D1D" else "#FECACA")
                val failFg = Color.parseColor(if (night) "#FCA5A5" else "#B91C1C")
                val row = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                    background = boxBg(dp, failBg, failBorder, 12f)
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt())
                }
                row.addView(
                    buildAvatarBadge(seat.alias, seat.roleBadge, seat.shortCode, seat.colorSlot, 28, seatStatusDotColor(st, night)),
                    LinearLayout.LayoutParams((28 * dp).toInt(), (28 * dp).toInt()).apply { marginEnd = (8 * dp).toInt() }
                )
                val reason = seat.errorReason.trim().ifEmpty {
                    if (st == RoundtableV2Logic.SEAT_TIMED_OUT) "响应超时" else "连接异常或目标忙碌"
                }
                row.addView(
                    TextView(activity).apply {
                        text = "${RoundtableV2Logic.seatDisplayName(seat)} 暂未收到回复 · $reason"
                        textSize = 12f
                        setTextColor(failFg)
                        setLineSpacing(0f, 1.25f)
                    },
                    LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (6 * dp).toInt() }
                )
                val isDoneState = rt.status.equals("DONE", ignoreCase = true)
                val btnRetry = TextView(activity).apply {
                    text = if (isDoneState) "单独追问此席" else "重试此席"
                    textSize = 11.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(failFg)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    maxLines = 1
                    background = InsetDrawable(
                        rippleBg(activity, dp, surfaceBg, failBorder, 999f, R.color.fed_ripple_red),
                        0, (6 * dp).toInt(), 0, (6 * dp).toInt()
                    )
                    setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val curStatusUp = currentRt.status.uppercase()
                        if (curStatusUp == "CONVERGING") {
                            Toast.makeText(activity, "正在汇总结论，请稍候再操作", Toast.LENGTH_SHORT).show()
                            return@setOnClickListener
                        }
                        if (curStatusUp != "DONE") {
                            runRoomAction("正在原地重试 ${RoundtableV2Logic.seatDisplayName(seat)}…", forceScrollBottom = true) {
                                app.api.retryRoundtableSeat(
                                    roundtableId = currentRt.roundtableId,
                                    seat = seat,
                                    topic = currentRt.topic,
                                    allowDirectRetry = true,
                                    hostTag = reqTag
                                ).roundtable
                            }
                        } else {
                            val curPolicy = RoundtableV2Logic.resolveInterjectPolicy(currentRt)
                            if (curPolicy.triggerRound) {
                                runRoomAction("正在向 ${RoundtableV2Logic.seatDisplayName(seat)} 单独追问…", forceScrollBottom = true) {
                                    app.api.retryRoundtableSeat(
                                        roundtableId = currentRt.roundtableId,
                                        seat = seat,
                                        topic = currentRt.topic,
                                        allowDirectRetry = false,
                                        hostTag = reqTag
                                    ).roundtable
                                }
                            } else {
                                insertMemberMention(seat.alias.ifBlank { seat.seatId })
                                val reasonMsg = curPolicy.limitBanner.ifBlank { "已预填 ${RoundtableV2Logic.seatDisplayName(seat)}" }
                                Toast.makeText(activity, reasonMsg, Toast.LENGTH_SHORT).show()
                            }
                        }
                    }
                }
                row.addView(btnRetry)
                streamBox.addView(
                    row,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (8 * dp).toInt()
                    }
                )
            }

            // --- Converging Status Bubble ---
            if (isConverging) {
                streamBox.addView(TextView(activity).apply {
                    text = "正在整理各轮观点与保留意见，生成三段式圆桌结论…"
                    textSize = 12.5f
                    gravity = Gravity.CENTER
                    setTextColor(accentBlueText)
                    background = boxBg(dp, Color.parseColor(if (night) "#132138" else "#EFF6FF"), Color.parseColor(if (night) "#264675" else "#BFDBFE"), 10f)
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (10 * dp).toInt())
                }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    bottomMargin = (8 * dp).toInt()
                })
            }

            // --- 3-Section Conclusion Card ---
            val sc = rt.summaryCard
            if (sc != null) {
                streamBox.addView(TextView(activity).apply {
                    text = "已生成本轮圆桌讨论结论"
                    textSize = 11.5f
                    gravity = Gravity.CENTER
                    setTextColor(mutedFg)
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (6 * dp).toInt())
                })

                val emeraldFg = Color.parseColor(if (night) "#6EE7B7" else "#047857")
                val emeraldBg = Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
                val amberFg = Color.parseColor(if (night) "#FCD34D" else "#92400E")
                val amberBg = Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
                val blueCardBg = Color.parseColor(if (night) "#132138" else "#EFF6FF")
                val blueCardBorder = Color.parseColor(if (night) "#264675" else "#BFDBFE")

                val cardShell = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    background = boxBg(dp, cardBg, borderSubtle, 14f)
                    clipToOutline = true
                }
                // Top 3dp Emerald Accent Bar
                cardShell.addView(
                    View(activity).apply { setBackgroundColor(emeraldFg) },
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, (3 * dp).toInt().coerceAtLeast(3))
                )
                val sumCard = LinearLayout(activity).apply {
                    orientation = LinearLayout.VERTICAL
                    setPadding((12 * dp).toInt(), (10 * dp).toInt(), (12 * dp).toInt(), (12 * dp).toInt())
                }
                val headRow = LinearLayout(activity).apply {
                    orientation = LinearLayout.HORIZONTAL
                    gravity = Gravity.CENTER_VERTICAL
                }
                headRow.addView(
                    ImageView(activity).apply {
                        setImageDrawable(FedUiHelper.buildTintedIcon(activity, R.drawable.ic_roundtable, emeraldFg, 17f))
                        importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
                    },
                    LinearLayout.LayoutParams((17 * dp).toInt(), (17 * dp).toInt()).apply { marginEnd = (6 * dp).toInt() }
                )
                headRow.addView(TextView(activity).apply {
                    text = "圆桌讨论结论"
                    textSize = 14.5f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(primaryFg)
                }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                val genTag = when (sc.generatedBy) {
                    "rule_fallback" -> " · 规则汇总"
                    "markdown_fallback" -> " · 结构化解析"
                    else -> ""
                }
                headRow.addView(TextView(activity).apply {
                    text = "共 ${rt.currentRound} 轮 · ${rt.seats.size} 位成员$genTag"
                    textSize = 11f
                    setTextColor(mutedFg)
                })
                sumCard.addView(headRow)

                // Section 1: 达成共识
                if (sc.consensus.isNotEmpty()) {
                    sumCard.addView(buildSectionCapsule(activity, dp, "1. 达成共识", emeraldFg, emeraldBg))
                    sc.consensus.forEachIndexed { idx, line ->
                        sumCard.addView(TextView(activity).apply {
                            text = "${idx + 1}. $line"
                            textSize = 13f
                            setTextColor(primaryFg)
                            setLineSpacing(0f, 1.32f)
                            setTextIsSelectable(true)
                            setPadding((2 * dp).toInt(), (2 * dp).toInt(), 0, (2 * dp).toInt())
                        })
                    }
                }

                // Section 2: 保留意见与分歧 (merged divergences + dissents; hidden when empty)
                val mergedDivs = RoundtableV2Logic.buildMergedDivergenceRows(sc)
                if (mergedDivs.isNotEmpty()) {
                    sumCard.addView(buildSectionCapsule(activity, dp, "2. 保留意见与分歧", amberFg, amberBg))
                    for (divRow in mergedDivs) {
                        val divCard = LinearLayout(activity).apply {
                            orientation = LinearLayout.VERTICAL
                            background = boxBg(dp, subtleBg, borderSubtle, 10f)
                            setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                        }
                        divCard.addView(TextView(activity).apply {
                            text = divRow.point
                            textSize = 13f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(primaryFg)
                            setPadding(0, 0, 0, (4 * dp).toInt())
                        })
                        for (pos in divRow.items) {
                            val posLine = LinearLayout(activity).apply {
                                orientation = LinearLayout.HORIZONTAL
                                gravity = Gravity.TOP
                                setPadding(0, (3 * dp).toInt(), 0, (2 * dp).toInt())
                            }
                            posLine.addView(
                                buildAvatarBadge(pos.seat, "", "", pos.colorSlot, 18),
                                LinearLayout.LayoutParams((18 * dp).toInt(), (18 * dp).toInt()).apply {
                                    marginEnd = (6 * dp).toInt()
                                    topMargin = (2 * dp).toInt()
                                }
                            )
                            val prc = UiFormatHelper.resolveRoleColor(activity, pos.colorSlot)
                            val ssb = android.text.SpannableStringBuilder().apply {
                                val head = "${pos.seat.ifBlank { "席位" }} · ${pos.stanceTag}"
                                append(head)
                                setSpan(
                                    android.text.style.ForegroundColorSpan(prc.fg),
                                    0,
                                    head.length,
                                    android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE
                                )
                                setSpan(
                                    android.text.style.StyleSpan(Typeface.BOLD),
                                    0,
                                    head.length,
                                    android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE
                                )
                                append("：${pos.reason}")
                            }
                            posLine.addView(TextView(activity).apply {
                                text = ssb
                                textSize = 12.5f
                                setTextColor(secFg)
                                setLineSpacing(0f, 1.28f)
                                setTextIsSelectable(true)
                            }, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f))
                            divCard.addView(posLine)
                        }
                        sumCard.addView(
                            divCard,
                            LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                                bottomMargin = (6 * dp).toInt()
                            }
                        )
                    }
                }

                // Section 3: 待你决策
                if (sc.decisionsNeeded.isNotEmpty() || sc.recommendedNextAction.isNotBlank()) {
                    val decBox = LinearLayout(activity).apply {
                        orientation = LinearLayout.VERTICAL
                        background = boxBg(dp, blueCardBg, blueCardBorder, 10f)
                        setPadding((10 * dp).toInt(), (8 * dp).toInt(), (10 * dp).toInt(), (8 * dp).toInt())
                    }
                    decBox.addView(TextView(activity).apply {
                        text = "3. 待你决策"
                        textSize = 12f
                        setTypeface(null, Typeface.BOLD)
                        setTextColor(accentBlueText)
                        setPadding(0, 0, 0, (4 * dp).toInt())
                    })
                    sc.decisionsNeeded.forEachIndexed { idx, line ->
                        decBox.addView(TextView(activity).apply {
                            text = "${idx + 1}. $line"
                            textSize = 13f
                            setTextColor(primaryFg)
                            setLineSpacing(0f, 1.3f)
                            setTextIsSelectable(true)
                            setPadding(0, (1 * dp).toInt(), 0, (2 * dp).toInt())
                        })
                    }
                    if (sc.recommendedNextAction.isNotBlank()) {
                        decBox.addView(TextView(activity).apply {
                            text = "建议下一步：${sc.recommendedNextAction}"
                            textSize = 12.5f
                            setTypeface(null, Typeface.BOLD)
                            setTextColor(accentBlueText)
                            setPadding(0, (4 * dp).toInt(), 0, 0)
                        })
                    }
                    sumCard.addView(
                        decBox,
                        LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                            topMargin = (8 * dp).toInt()
                        }
                    )
                }

                // Bottom Decision CTA Row (360dp@1.3x zero clip, 44dp minHeight)
                val stackCtas = activity.resources.configuration.fontScale >= 1.25f
                val ctaRow = LinearLayout(activity).apply {
                    orientation = if (stackCtas) LinearLayout.VERTICAL else LinearLayout.HORIZONTAL
                    setPadding(0, (10 * dp).toInt(), 0, 0)
                }
                val btnDebateMore = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                    text = "就分歧再聊一轮"
                    textSize = 12.5f
                    minHeight = (44 * dp).toInt()
                    minWidth = 0
                    minimumWidth = 0
                    insetTop = 0
                    insetBottom = 0
                    maxLines = 2
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                    setTextColor(primaryFg)
                    setOnClickListener {
                        val curPolicy = RoundtableV2Logic.resolveInterjectPolicy(currentRt)
                        if (!curPolicy.triggerRound) {
                            val reason = curPolicy.limitBanner.ifBlank { curPolicy.hintText }
                            Toast.makeText(activity, reason, Toast.LENGTH_SHORT).show()
                            return@setOnClickListener
                        }
                        triggerInterject(RoundtableV2Logic.buildDebateDivergencePrompt(currentRt), explicitTargets = emptyList())
                    }
                }
                val btnAdopt = MaterialButton(activity).apply {
                    text = if (onAdoptConsensus != null) "采纳共识并执行" else "采纳并复制结论"
                    textSize = 12.5f
                    minHeight = (44 * dp).toInt()
                    minWidth = 0
                    minimumWidth = 0
                    insetTop = 0
                    insetBottom = 0
                    maxLines = 2
                    setPadding((8 * dp).toInt(), (4 * dp).toInt(), (8 * dp).toInt(), (4 * dp).toInt())
                    backgroundTintList = ColorStateList.valueOf(accentBlue)
                    setTextColor(Color.WHITE)
                    setOnClickListener {
                        val adopted = RoundtableV2Logic.buildFullConclusionMarkdown(currentRt)
                        val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("roundtable_consensus", adopted))
                        if (onAdoptConsensus != null) {
                            onAdoptConsensus.invoke(adopted)
                            GlobalMoreSheetHelper.dismissAllMenuSheets(activity)
                            Toast.makeText(activity, "已将圆桌结论填入输入框", Toast.LENGTH_SHORT).show()
                        } else {
                            Toast.makeText(activity, "已复制圆桌结论", Toast.LENGTH_SHORT).show()
                        }
                    }
                }
                if (stackCtas) {
                    ctaRow.addView(btnAdopt, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    })
                    ctaRow.addView(btnDebateMore, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                } else {
                    ctaRow.addView(btnDebateMore, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (8 * dp).toInt() })
                    ctaRow.addView(btnAdopt, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.15f))
                }
                sumCard.addView(ctaRow)

                val btnCopy = TextView(activity).apply {
                    text = "复制完整结论（Markdown）"
                    textSize = 12f
                    setTypeface(null, Typeface.BOLD)
                    setTextColor(secFg)
                    gravity = Gravity.CENTER
                    minHeight = (44 * dp).toInt()
                    background = InsetDrawable(rippleBg(activity, dp, Color.TRANSPARENT, Color.TRANSPARENT, 8f), 0, (4 * dp).toInt(), 0, (4 * dp).toInt())
                    setPadding((8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt(), (8 * dp).toInt())
                    isClickable = true
                    isFocusable = true
                    setOnClickListener {
                        val md = RoundtableV2Logic.buildFullConclusionMarkdown(currentRt)
                        val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                        cm?.setPrimaryClip(ClipData.newPlainText("roundtable_conclusion", md))
                        Toast.makeText(activity, "已复制完整圆桌结论", Toast.LENGTH_SHORT).show()
                    }
                }
                sumCard.addView(btnCopy, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                    topMargin = (2 * dp).toInt()
                })

                cardShell.addView(sumCard)
                streamBox.addView(
                    cardShell,
                    LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                        bottomMargin = (6 * dp).toInt()
                    }
                )
            }

            updateControlTickerText(rt)

            val hasNewContent = rt.messages.size > prevMsgCount || (!prevHasSummary && rt.summaryCard != null)
            if (forceScrollBottom || (hasNewContent && !userScrolledUp)) {
                scroll.post {
                    if (isAlive()) scroll.fullScroll(View.FOCUS_DOWN)
                }
            }
        }

        // --- Button Listeners ---
        btnMention.setOnClickListener {
            val options = currentRt.seats.map { seat ->
                val name = RoundtableV2Logic.seatDisplayName(seat)
                val st = RoundtableV2Logic.seatStateLabel(seat.state)
                val sub = buildString {
                    if (seat.roleBadge.isNotBlank()) append(seat.roleBadge).append(" · ")
                    append(st)
                    append(" · 点击插入提及")
                }
                ThemeHelper.SheetAction(title = name, subtitle = sub) {
                    insertMemberMention(seat.alias.ifBlank { seat.roleBadge.ifBlank { seat.seatId } })
                }
            }
            if (options.isEmpty()) return@setOnClickListener
            val dlg = ThemeHelper.showActionSheet(
                context = activity,
                title = "选择要 @ 追问的群成员",
                subtitle = "留空不 @ 则向全员广播补充或开启下一轮",
                options = options
            )
            dlg.behavior.isDraggable = false
            GlobalMoreSheetHelper.showOverlaySheet(activity, dlg)
        }

        btnSendInterject.setOnClickListener {
            triggerInterject(etInterject.text?.toString().orEmpty(), explicitTargets = null, clearInputOnSuccess = true)
        }

        btnConverge.setOnClickListener {
            runRoomAction("正在收敛圆桌结论…", forceScrollBottom = true) {
                app.api.convergeRoundtable(currentRt.roundtableId, reqTag)
            }
        }

        btnNextRound.setOnClickListener {
            if (currentRt.status.equals("RUNNING", ignoreCase = true) && currentRt.currentRound < currentRt.maxRounds) {
                runRoomAction("正在推进至第 ${currentRt.currentRound + 1} 轮…", forceScrollBottom = true) {
                    app.api.advanceRoundtableNext(currentRt.roundtableId, reqTag)
                }
            } else {
                triggerInterject(RoundtableV2Logic.buildDebateDivergencePrompt(currentRt), explicitTargets = emptyList())
            }
        }

        btnStopAll.setOnClickListener {
            val cbCtrlC = CheckBox(activity).apply {
                text = "同时向仍在思考的本机席位发送 Ctrl+C"
                textSize = 13f
                setTextColor(primaryFg)
                isChecked = false
            }
            val (confirmSheet, confirmRoot) = ThemeHelper.createStyledSheet(activity)
            confirmSheet.behavior.isDraggable = false
            confirmRoot.addView(
                ThemeHelper.createSheetHeader(
                    activity,
                    "停止本场圆桌讨论？",
                    "立即停止后续并发派发并清理尚未发出的圆桌排队消息"
                )
            )
            confirmRoot.addView(cbCtrlC, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                bottomMargin = (12 * dp).toInt()
            })
            val row = LinearLayout(activity).apply { orientation = LinearLayout.HORIZONTAL }
            val bCancel = MaterialButton(activity, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "取消"
                minHeight = (48 * dp).toInt()
                insetTop = 0
                insetBottom = 0
                setTextColor(ContextCompat.getColor(activity, R.color.text_secondary))
                setOnClickListener { confirmSheet.dismiss() }
            }
            val bStop = MaterialButton(activity).apply {
                text = "确认停止"
                minHeight = (48 * dp).toInt()
                insetTop = 0
                insetBottom = 0
                backgroundTintList = ColorStateList.valueOf(Color.parseColor("#DC2626"))
                setTextColor(Color.WHITE)
                setOnClickListener {
                    val sendCtrlC = cbCtrlC.isChecked
                    confirmSheet.dismiss()
                    runRoomAction("正在停止圆桌讨论…") {
                        app.api.stopRoundtable(currentRt.roundtableId, sendCtrlC, reqTag)
                    }
                }
            }
            row.addView(bCancel, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f).apply { marginEnd = (10 * dp).toInt() })
            row.addView(bStop, LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1.2f))
            confirmRoot.addView(row)
            ThemeHelper.applyBottomSheetInsets(confirmRoot)
            confirmSheet.setContentView(confirmRoot)
            GlobalMoreSheetHelper.showOverlaySheet(activity, confirmSheet)
        }

        fun launchBackfillFetch() {
            refreshJob = scope.launch {
                val fresh = try {
                    withContext(Dispatchers.IO) { app.api.getRoundtable(currentRt.roundtableId, reqTag) }
                } catch (e: CancellationException) {
                    throw e
                } catch (_: Throwable) {
                    null
                }
                if (!isAlive()) {
                    gapBackfill.reset()
                    return@launch
                }
                val res = gapBackfill.onFetchCompleted(
                    current = currentRt,
                    fresh = fresh,
                    actionInFlight = roomActionInFlight
                )
                if (res.applySnapshot) {
                    roomRenderSeq++
                    renderRoom(res.updatedRecord, false)
                    ensurePollingActive()
                } else if (res.updatedRecord !== currentRt) {
                    currentRt = res.updatedRecord
                }
                if (res.shouldFollowupBackfill) {
                    if (fresh == null) delay(500L)
                    if (isAlive()) launchBackfillFetch() else gapBackfill.reset()
                }
            }
        }

        scheduleGapBackfill = {
            if (isAlive() && gapBackfill.requestBackfill()) {
                launchBackfillFetch()
            }
        }

        // --- Real-time WS `roundtable_updated` Subscriber (event_seq monotonic dedup + gap backfill) ---
        val wsListener = RoundtableV2Logic.RoundtableEventListener { evHostId, event ->
            if (!isAlive() || evHostId != reqTag.hostId || event.roundtableId != currentRt.roundtableId) return@RoundtableEventListener
            val merged = RoundtableV2Logic.mergeRoundtableUpdateEvent(currentRt, event)
            if (merged.applied) {
                roomRenderSeq++
                renderRoom(merged.roundtable, false)
                ensurePollingActive()
            }
            if (merged.needsFullRefresh) {
                scheduleGapBackfill()
            }
        }

        ensurePollingActive = {
            val active = currentRt.status.equals("RUNNING", ignoreCase = true) ||
                currentRt.status.equals("CONVERGING", ignoreCase = true)
            if (active && pollJob?.isActive != true && isAlive()) {
                pollJob = scope.launch {
                    while (isActive && isAlive()) {
                        delay(4_000L)
                        if (!isAlive()) break
                        if (!roomActionInFlight && actionJob?.isActive != true && !gapBackfill.inFlight) {
                            val seqBefore = roomRenderSeq
                            runCatching {
                                val fresh = withContext(Dispatchers.IO) { app.api.getRoundtable(currentRt.roundtableId, reqTag) }
                                if (isAlive() && !roomActionInFlight && !gapBackfill.inFlight &&
                                    ((fresh.eventSeq > 0L && fresh.eventSeq >= currentRt.eventSeq) ||
                                        (fresh.eventSeq == 0L && roomRenderSeq == seqBefore))
                                ) {
                                    roomRenderSeq++
                                    renderRoom(fresh, false)
                                }
                            }
                        }
                        if (!currentRt.status.equals("RUNNING", ignoreCase = true) &&
                            !currentRt.status.equals("CONVERGING", ignoreCase = true)
                        ) {
                            break
                        }
                    }
                }
            }
        }

        sheet.setOnDismissListener {
            closed = true
            gapBackfill.reset()
            RoundtableV2Logic.unregisterEventListener(wsListener)
            pollJob?.cancel()
            tickerJob?.cancel()
            actionJob?.cancel()
            refreshJob?.cancel()
        }

        renderRoom(currentRt, true)
        sheet.setContentView(root)
        if (!GlobalMoreSheetHelper.pushPageAndShow(
                activity = activity,
                routeKey = "rt_room",
                dialog = sheet,
                reopenSelf = { showRoundtableRoomSheet(activity, scope, currentRt, onAdoptConsensus) }
            )
        ) {
            return null
        }

        RoundtableV2Logic.registerEventListener(wsListener)
        ensurePollingActive()

        // 1s lightweight timer tick for live thinking elapsed seconds & deadline countdown (no DOM rebuild)
        tickerJob = scope.launch {
            while (isActive && isAlive()) {
                delay(1_000L)
                if (!isAlive()) break
                if (currentRt.status.equals("RUNNING", ignoreCase = true) ||
                    currentRt.status.equals("CONVERGING", ignoreCase = true)
                ) {
                    updateControlTickerText(currentRt)
                }
            }
        }

        // Immediate sync once opened via unified gapBackfill controller so concurrent WS gaps never get dropped
        scheduleGapBackfill()
        return sheet
    }

    private fun buildSectionCapsule(ctx: Context, dp: Float, title: String, fg: Int, bg: Int): TextView =
        TextView(ctx).apply {
            text = title
            textSize = 11.5f
            setTypeface(null, Typeface.BOLD)
            setTextColor(fg)
            background = boxBg(dp, bg, Color.TRANSPARENT, 999f)
            setPadding((9 * dp).toInt(), (3 * dp).toInt(), (9 * dp).toInt(), (3 * dp).toInt())
            layoutParams = LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
                topMargin = (9 * dp).toInt()
                bottomMargin = (5 * dp).toInt()
            }
        }

    private fun buildStancePillView(
        ctx: Context,
        dp: Float,
        night: Boolean,
        badge: RoundtableV2Logic.StanceBadge
    ): TextView {
        val (fg, bg) = when (badge.kind) {
            RoundtableV2Logic.StanceKind.OPENING ->
                Color.parseColor(if (night) "#CBD5E1" else "#475569") to Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            RoundtableV2Logic.StanceKind.AGREE ->
                Color.parseColor(if (night) "#6EE7B7" else "#047857") to Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
            RoundtableV2Logic.StanceKind.DISAGREE ->
                Color.parseColor(if (night) "#FCA5A5" else "#B91C1C") to Color.parseColor(if (night) "#3B1519" else "#FEF2F2")
            RoundtableV2Logic.StanceKind.RESERVE ->
                Color.parseColor(if (night) "#FCD34D" else "#92400E") to Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
            RoundtableV2Logic.StanceKind.SUPPLEMENT ->
                Color.parseColor(if (night) "#93C5FD" else "#1D4ED8") to Color.parseColor(if (night) "#172554" else "#EFF6FF")
        }
        return TextView(ctx).apply {
            text = badge.label
            textSize = 10.5f
            setTypeface(null, Typeface.BOLD)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
            setTextColor(fg)
            background = boxBg(dp, bg, Color.TRANSPARENT, 999f)
            setPadding((7 * dp).toInt(), (2 * dp).toInt(), (7 * dp).toInt(), (2 * dp).toInt())
        }
    }

    private fun appendDebateSectionBlock(
        ctx: Context,
        dp: Float,
        parent: LinearLayout,
        label: String,
        fg: Int,
        bg: Int,
        bodyFg: Int,
        lines: List<String>
    ) {
        parent.addView(TextView(ctx).apply {
            text = label
            textSize = 11f
            setTypeface(null, Typeface.BOLD)
            setTextColor(fg)
            background = boxBg(dp, bg, Color.TRANSPARENT, 6f)
            setPadding((6 * dp).toInt(), (2 * dp).toInt(), (6 * dp).toInt(), (2 * dp).toInt())
        }, LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT).apply {
            topMargin = if (parent.childCount > 0) (6 * dp).toInt() else 0
            bottomMargin = (3 * dp).toInt()
        })
        for (line in lines) {
            parent.addView(TextView(ctx).apply {
                text = "• $line"
                textSize = 13f
                setTextColor(bodyFg)
                setLineSpacing(0f, 1.32f)
                setTextIsSelectable(true)
                setPadding((2 * dp).toInt(), (1 * dp).toInt(), 0, (2 * dp).toInt())
            })
        }
    }

    private fun seatStatusDotColor(state: String, night: Boolean): Int = when (RoundtableV2Logic.normalizeSeatState(state)) {
        RoundtableV2Logic.SEAT_QUEUED -> Color.parseColor(if (night) "#FBBF24" else "#D97706")
        RoundtableV2Logic.SEAT_THINKING -> Color.parseColor(if (night) "#60A5FA" else "#2563EB")
        RoundtableV2Logic.SEAT_REPLIED -> Color.parseColor(if (night) "#34D399" else "#047857")
        RoundtableV2Logic.SEAT_FAILED -> Color.parseColor(if (night) "#F87171" else "#DC2626")
        RoundtableV2Logic.SEAT_TIMED_OUT -> Color.parseColor(if (night) "#FBBF24" else "#D97706")
        else -> Color.parseColor(if (night) "#64748B" else "#94A3B8")
    }

    private fun phaseVisual(rt: Wave3AndroidLogic.RoundtableRecord, night: Boolean): Triple<String, Int, Int> {
        val label = RoundtableV2Logic.phaseBadgeLabel(rt)
        val statusUp = rt.status.trim().uppercase()
        if (statusUp == "STOPPED") {
            return Triple(
                label,
                Color.parseColor(if (night) "#CBD5E1" else "#475569"),
                Color.parseColor(if (night) "#1E293B" else "#F1F5F9")
            )
        }
        if (statusUp == "TIMED_OUT") {
            return Triple(
                label,
                Color.parseColor(if (night) "#FCD34D" else "#92400E"),
                Color.parseColor(if (night) "#2E2009" else "#FFFBEB")
            )
        }
        return when (RoundtableV2Logic.resolveEffectivePhase(rt)) {
            RoundtableV2Logic.PHASE_COMPLETED -> Triple(
                label,
                Color.parseColor(if (night) "#6EE7B7" else "#047857"),
                Color.parseColor(if (night) "#0D2B22" else "#ECFDF5")
            )
            RoundtableV2Logic.PHASE_CROSS_DEBATE,
            RoundtableV2Logic.PHASE_FOLLOWUP -> Triple(
                label,
                Color.parseColor(if (night) "#A5B4FC" else "#4338CA"),
                Color.parseColor(if (night) "#1E1B4B" else "#EEF2FF")
            )
            else -> Triple(
                label,
                Color.parseColor(if (night) "#93C5FD" else "#1D4ED8"),
                Color.parseColor(if (night) "#172554" else "#EFF6FF")
            )
        }
    }
}
