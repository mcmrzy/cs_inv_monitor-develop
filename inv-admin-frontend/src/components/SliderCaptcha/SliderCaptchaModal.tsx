import React, { useRef, useState } from 'react'
import SliderCaptcha from 'rc-slider-captcha'
import { Modal, App } from 'antd'
import {
  LoadingOutlined,
  SmileOutlined,
  MehOutlined,
  RedoOutlined,
  SafetyOutlined,
} from '@ant-design/icons'
import useTranslation from '@/hooks/useTranslation'
import { API_BASE } from '@/utils/urls'

interface SliderCaptchaModalProps {
  open: boolean
  onCancel: () => void
  onSuccess: (token: string) => void
  apiUrl?: string
}

const SliderCaptchaModal: React.FC<SliderCaptchaModalProps> = ({
  open,
  onCancel,
  onSuccess,
  // 与全局 axios 实例同源：默认取 API_BASE，保证验证码请求与其它 API 一样走配置的 API 域
  apiUrl = API_BASE,
}) => {
  const { message } = App.useApp()
  const { t } = useTranslation()
  const challengeRef = useRef('')

  const [width, setWidth] = useState(0)
  const sizeObserver = useRef<ResizeObserver>()
  const measure = React.useCallback((node: HTMLDivElement | null) => {
    sizeObserver.current?.disconnect()
    if (!node) return
    const sync = () => setWidth(Math.min(320, node.clientWidth))
    sync()
    const observer = new ResizeObserver(sync)
    observer.observe(node)
    sizeObserver.current = observer
  }, [])

  // 请求拼图数据
  const request = async () => {
    try {
      const response = await fetch(`${apiUrl}/captcha/generate`)
      const result = await response.json()
      if (!response.ok || result.code !== 0 || !result.data?.challengeId) {
        throw new Error(result.message || t('captcha.generateFailed'))
      }
      challengeRef.current = result.data.challengeId

      return {
        bgUrl: result.data.bgUrl,
        puzzleUrl: result.data.puzzleUrl,
      }
    } catch (error) {
      message.error(t('captcha.generateFailed'))
      throw error
    }
  }

  // 验证滑块位置
  const onVerify = async (data: { x: number; y: number; duration: number; trail: [number, number][] }) => {
    try {
      if (!challengeRef.current) {
        throw new Error(t('captcha.retry'))
      }
      const response = await fetch(`${apiUrl}/captcha/verify`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({
          challengeId: challengeRef.current,
          x: Math.round(data.x * 320 / width),
          duration: data.duration,
        }),
      })
      challengeRef.current = ''

      const result = await response.json()

      if (response.ok && result.code === 0 && result.data?.verified) {
        onSuccess(result.data.verifyToken)
        message.success(t('captcha.success'))
        return Promise.resolve()
      }

      message.error(result.message || t('captcha.retry'))
      return Promise.reject(new Error(result.message || t('captcha.failed')))
    } catch (error) {
      message.error(t('captcha.retry'))
      return Promise.reject(error)
    }
  }

  return (
    <Modal
      title={
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, height: 20 }}>
          <div style={{ 
            width: 28, 
            height: 28, 
            borderRadius: 6, 
            background: 'linear-gradient(135deg, #0D47A1 0%, #1677ff 100%)', 
            display: 'flex', 
            alignItems: 'center', 
            justifyContent: 'center',
            boxShadow: '0 2px 8px rgba(22,119,255,0.3)'
          }}>
            <SafetyOutlined style={{ color: '#fff', fontSize: 14 }} />
          </div>
          <span style={{ fontSize: 16, fontWeight: 500 }}>{t('captcha.title')}</span>
        </div>
      }
      open={open}
      onCancel={onCancel}
      footer={null}
      width={420}
      centered
      destroyOnClose
      styles={{
        body: { padding: 0 },
        header: { 
          marginBottom: 0,
          padding: '12px 20px 16px',
          borderBottom: '1px solid #e2e8f0',
        },
      }}
      className="slider-captcha-modal"
    >
      <div style={{ padding: '16px clamp(6px, 3vw, 16px)' }}>
        {/* Tip Text */}
        <p style={{ 
          color: '#475569', 
          marginBottom: 20, 
          fontSize: 14,
          textAlign: 'center',
          fontWeight: 500
        }}>
          {t('captcha.drag')}
        </p>

        {/* Slider Captcha Container with Custom Styles */}
        <div ref={measure} style={{
          maxWidth: 322, margin: '0 auto', position: 'relative',
          borderRadius: 16,
          overflow: 'hidden',
          boxShadow: '0 4px 16px rgba(0, 0, 0, 0.08)',
          border: '1px solid #e2e8f0',
          background: '#fff',
        }}>
          {width > 0 && <SliderCaptcha
            key={width}
            mode="embed"
            request={request}
            onVerify={onVerify}
            bgSize={{ width, height: width / 2 }}
            puzzleSize={{ width: 60 * width / 320 }}
            showRefreshIcon
            autoRefreshOnError
            errorHoldDuration={1000}
            limitErrorCount={3}
            tipText={{
              default: width < 300 ? t('captcha.title') : t('captcha.drag'),
              loading: t('captcha.loading'),
              moving: t('captcha.moving'),
              verifying: t('captcha.verifying'),
              success: t('captcha.success'),
              error: t('captcha.failed'),
              errors: t('captcha.tooFrequent'),
              loadFailed: t('captcha.loadFailed'),
            }}
            tipIcon={{
              default: <SafetyOutlined style={{ fontSize: 18 }} />,
              loading: <LoadingOutlined style={{ fontSize: 18 }} />,
              success: <SmileOutlined style={{ fontSize: 18, color: '#059669' }} />,
              error: <MehOutlined style={{ fontSize: 18, color: '#dc2626' }} />,
              refresh: <RedoOutlined style={{ fontSize: 18 }} />,
            }}
            style={{
              '--rcsc-primary': '#1677ff',
              '--rcsc-primary-light': '#e6f4ff',
              '--rcsc-success': '#059669',
              '--rcsc-error': '#dc2626',
              '--rcsc-border-color': '#e2e8f0',
              '--rcsc-track-height': '42px',
              '--rcsc-handle-size': '42px',
              borderRadius: 12,
              overflow: 'hidden',
            } as React.CSSProperties}
          />}
        </div>
      </div>
    </Modal>
  )
}

export default SliderCaptchaModal
