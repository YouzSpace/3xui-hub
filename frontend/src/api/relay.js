import client from './client'

/**
 * 中转域 API（/admin-api/relay/*，session cookie 鉴权）。
 *
 * 只封装「读」：中转页是只读的链路视图，规则的增删改在「转发」页、
 * 线路的增删改在「隧道」页（同一组端点，见 server/internal/handler/admin/relay_domain.go）。
 */
export const relayApi = {
  /**
   * 线路列表。
   * data = [{ id, name, protocol, engine, ip_preference, probe_target_host,
   *           probe_target_port, traffic_ratio, status, sort,
   *           forward_count, entry_nodes: number[], entry_names: string[] }]
   */
  listTunnels: () => client.get('/admin-api/relay/tunnels'),

  /**
   * 转发规则列表。
   * @param {{ tunnel_id?: number }} [params] 传 tunnel_id 只取该线路下的规则
   * data = [{ id, tunnel_id, name, remote_addr, strategy, status, ...,
   *           ports: [{ id, forward_id, node_id, port, in_ip }],
   *           tunnel_name }]
   */
  listForwards: (params) => client.get('/admin-api/relay/forwards', { params }),
}

export default relayApi
