package io.qzz.ifly.agychat

import android.content.Context
import android.util.AttributeSet
import androidx.appcompat.widget.AppCompatTextView

/**
 * Lightweight [AppCompatTextView] subclass that forwards [onSelectionChanged] events
 * directly to an optional listener with zero per-frame (`OnPreDrawListener`) overhead.
 *
 * Guards against callbacks triggered during [AppCompatTextView] superclass construction
 * before subclass field initialization completes.
 */
class SelectionAwareTextView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
    defStyleAttr: Int = android.R.attr.textViewStyle
) : AppCompatTextView(context, attrs, defStyleAttr) {

    private var isConstructed: Boolean = false

    var onSelectionChangedListener: ((SelectionAwareTextView, Int, Int) -> Unit)? = null

    init {
        isConstructed = true
    }

    override fun onSelectionChanged(selStart: Int, selEnd: Int) {
        super.onSelectionChanged(selStart, selEnd)
        if (!isConstructed) return
        onSelectionChangedListener?.invoke(this, selStart, selEnd)
    }
}
