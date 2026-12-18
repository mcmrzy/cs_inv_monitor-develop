import { useEffect, useState } from 'react'
import { Alert, Button, Collapse, Empty, Space, Tag, Typography } from 'antd'
import { useQuery } from '@tanstack/react-query'
import api from '@/services/api'

const base = '/models/factory-catalog'

type CatalogFile = { id: string; name: string; kind: string; board_version_id?: number; product_id?: number }

interface Catalog {
  boards: { id: number; model: string; notes: string }[]
  versions: { id: number; board_id: number; version: string; notes: string }[]
  products: { id: number; code: string; kind: string; name: string; notes: string; supplier: string }[]
  parts: { product_id: number; version_id: number; quantity: number }[]
  files: CatalogFile[]
  orders: { id: number; version_id: number; part: string; supplier: string; reference: string; quantity: number; notes: string }[]
}

const kindLabels: Record<string, [string, string]> = {
  schematic: ['原理图', 'Schematic'], pcb: ['PCB', 'PCB'], placement: ['贴片坐标', 'Placement'], gerber: ['Gerber', 'Gerber'],
  bom: ['BOM', 'BOM'], purchase: ['元器件下单数据', 'Component orders'], structure: ['结构件', 'Mechanical'],
  wiring: ['线材', 'Wiring'], supplier: ['供应商资料', 'Supplier data'], appearance: ['外观图片', 'Product photo'],
  registers: ['软件地址定义', 'Register definitions'], other: ['其它资料', 'Other'],
}

async function getAttachment(file: CatalogFile) {
  const { data } = await api.get<Blob>(`${base}/files/${file.id}`, { responseType: 'blob' })
  return data
}

function Photo({ file, alt }: { file: CatalogFile; alt: string }) {
  const [src, setSrc] = useState('')
  useEffect(() => {
    let active = true
    let url = ''
    setSrc('')
    getAttachment(file).then((blob) => {
      if (!active || !['image/png', 'image/jpeg', 'image/webp'].includes(blob.type)) return
      url = URL.createObjectURL(blob)
      setSrc(url)
    }).catch(() => {})
    return () => {
      active = false
      if (url) URL.revokeObjectURL(url)
    }
  }, [file])
  return src ? <img src={src} alt={alt} style={{ display: 'block', maxWidth: 300, maxHeight: 220, objectFit: 'contain' }} /> : null
}

export default function FactoryCatalog({ zh, modelCode }: { zh: boolean; modelCode?: string }) {
  const [downloadError, setDownloadError] = useState('')
  const catalog = useQuery({
    queryKey: ['factory-engineering-catalog'],
    queryFn: async () => (await api.get<Catalog>(base)).data,
    retry: false,
  })

  async function download(file: CatalogFile) {
    setDownloadError('')
    try {
      const blob = await getAttachment(file)
      const url = URL.createObjectURL(blob)
      const link = document.createElement('a')
      link.href = url
      link.download = file.name
      link.click()
      window.setTimeout(() => URL.revokeObjectURL(url), 1000)
    } catch {
      setDownloadError(zh ? '附件下载失败，请重试。' : 'The attachment could not be downloaded. Try again.')
    }
  }

  const files = (items: CatalogFile[]) => <Space wrap>{items.map((file) =>
    <Button key={file.id} onClick={() => void download(file)}>{kindLabels[file.kind]?.[zh ? 0 : 1] || file.kind} · {file.name}</Button>,
  )}</Space>

  if (catalog.isLoading) return <Typography.Text>{zh ? '正在读取生产资料' : 'Loading manufacturing records'}</Typography.Text>
  if (!catalog.data || catalog.isError) return <Alert type="warning" showIcon
    message={zh ? '暂时无法读取生产资料' : 'Manufacturing records are unavailable'}
    action={<Button onClick={() => void catalog.refetch()}>{zh ? '重试' : 'Retry'}</Button>} />

  const data = catalog.data
  const versions = new Map(data.versions.map((version) => [version.id, version]))
  const boards = new Map(data.boards.map((board) => [board.id, board]))
  const products = data.products.filter((product) => !modelCode || product.code === modelCode)
  const productItems = products.map((product) => {
    const attachments = data.files.filter((file) => file.product_id === product.id)
    const photo = attachments.find((file) => file.kind === 'appearance')
    return {
      key: String(product.id), label: `${product.code} · ${product.name}`,
      children: <Space direction="vertical" size="middle">
        <Tag>{product.kind === 'inverter' ? (zh ? '逆变器' : 'Inverter') : (zh ? '电池包' : 'Battery pack')}</Tag>
        {photo && <Photo file={photo} alt={product.name} />}
        {product.supplier && <Typography.Text>{zh ? '供应商 · ' : 'Suppliers · '}{product.supplier}</Typography.Text>}
        {product.notes && <Typography.Paragraph style={{ whiteSpace: 'pre-wrap' }}>{product.notes}</Typography.Paragraph>}
        <Space wrap>{data.parts.filter((part) => part.product_id === product.id).map((part) => {
          const version = versions.get(part.version_id)
          const board = version && boards.get(version.board_id)
          return <Tag key={part.version_id}>{board?.model} · {version?.version} × {part.quantity}</Tag>
        })}</Space>
        {files(attachments)}
      </Space>,
    }
  })

  return <Space direction="vertical" style={{ width: '100%' }}>
    {downloadError && <Alert type="error" showIcon message={downloadError} />}
    {productItems.length ? <Collapse defaultActiveKey={modelCode ? productItems.map(({key}) => key) : []} items={productItems} />
      : <Empty description={zh ? '暂无整机资料' : 'No product records yet'} />}
    {!modelCode && <>
      <Typography.Title level={5}>{zh ? '板卡与版本' : 'Boards and revisions'}</Typography.Title>
      <Collapse items={data.boards.map((board) => ({
        key: String(board.id), label: board.model,
        children: <Space direction="vertical" style={{ width: '100%' }}>
          {board.notes && <Typography.Paragraph style={{ whiteSpace: 'pre-wrap' }}>{board.notes}</Typography.Paragraph>}
          <Collapse items={data.versions.filter((version) => version.board_id === board.id).map((version) => ({
            key: String(version.id), label: version.version,
            children: <Space direction="vertical">
              {version.notes && <Typography.Paragraph style={{ whiteSpace: 'pre-wrap' }}>{version.notes}</Typography.Paragraph>}
              {files(data.files.filter((file) => file.board_version_id === version.id))}
              {data.orders.filter((order) => order.version_id === version.id).map((order) =>
                <Typography.Text key={order.id}>
                  {zh ? '下单 · ' : 'Order · '}{order.reference} · {order.part} × {order.quantity} · {order.supplier}
                  {order.notes && ` · ${order.notes}`}
                </Typography.Text>,
              )}
            </Space>,
          }))} />
        </Space>,
      }))} />
    </>}
  </Space>
}
