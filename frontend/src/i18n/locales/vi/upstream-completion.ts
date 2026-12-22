// Vietnamese translations for messages introduced by upstream after the fork diverged.
export default {
  pagination: {
    pageOfAtLeast: 'Trang {page} trên ít nhất {total} trang',
    ofAtLeast: 'trên ít nhất',
  },
  keys: {
    ccsClientSelect: {
      transportTitle: 'Chọn giao thức truyền Codex',
      codexHttp: 'Codex CLI (HTTP)',
      codexHttpDesc: 'Sử dụng truyền phát HTTP',
      codexWebSocket: 'Codex CLI (WebSocket)',
      codexWebSocketDesc: 'Gateway và mọi reverse proxy phải hỗ trợ WebSocket',
    },
  },
  usage: {
    statsUnavailable: 'Không có thống kê sử dụng',
  },
  monitorCommon: {
    providers: { ollama_cloud: 'Ollama Cloud' },
  },
  admin: {
    channels: {
      form: {
        codexVideoReadBridge: 'Cầu nối đọc video Codex (video_read)',
        codexVideoReadBridgeHint: 'Kiểm soát việc tạm lưu MP4 trong bộ nhớ qua /v1/files và cầu nối video_read phía máy chủ cho các yêu cầu /v1/responses không truyền phát trong các nhóm OpenAI của kênh này (mặc định áp dụng cho tài khoản OpenAI OAuth kết nối trực tiếp; tài khoản API key phải bật riêng ở cấp tài khoản; thiết lập cấp tài khoản được ưu tiên). Chọn "Theo cấu hình toàn cục" sẽ không đặt cấu hình ghi đè ở cấp kênh.',
        codexVideoReadBridgeInherit: 'Theo cấu hình toàn cục',
        codexVideoReadBridgeEnabled: 'Bật',
        codexVideoReadBridgeDisabled: 'Tắt',
      },
    },
    users: {
      sortAllMatchingUsers: 'Sắp xếp tất cả người dùng phù hợp',
    },
    groups: {
      platforms: { ollama_cloud: 'Ollama Cloud' },
      codexModelsManifest: {
        keepHiddenAutoModes: 'Giữ các chế độ tự động Codex bị upstream ẩn',
        keepHiddenAutoModesHint: 'Giữ lại thay vì xóa các chế độ tự động như codex-auto-review mà upstream đã ẩn khỏi danh sách chọn model. Khi đó Codex duyệt các yêu cầu phê duyệt bằng model chuyên dụng; manifest upstream không thay đổi vẫn giữ ETag. Mặc định tắt.',
      },
      compositeRoutes: {
        candidatePlatforms: 'Nền tảng ứng viên',
        sources: {
          accountModel: 'Ánh xạ tài khoản',
          accountPool: 'Nhóm tài khoản',
        },
      },
    },
    riskControl: {
      inputDetailUpstreamError: 'Chi tiết từ chối từ upstream',
      action: {
        claudeSafeguard: 'Cơ chế bảo vệ Claude',
        openaiSafety: 'Upstream từ chối vì lý do an toàn',
      },
      excludedAccounts: {
        title: 'Tài khoản loại trừ',
        hint: 'Tìm và thêm tài khoản upstream (cả OAuth và API Key) trong các nhóm kiểm duyệt đã chọn; yêu cầu định tuyến tới các tài khoản này được bỏ qua kiểm duyệt nội dung với ưu tiên cao nhất.',
        searchPlaceholder: 'Tìm tài khoản theo tên hoặc #ID...',
        selectGroupFirst: 'Chọn ít nhất một nhóm kiểm duyệt ở trên trước khi tìm tài khoản',
        scopeAllHint: 'Đang tìm tài khoản upstream trong tất cả nhóm',
        scopeSelectedHint: 'Đang tìm tài khoản upstream trong {count} nhóm kiểm duyệt đã chọn',
        summaryNone: 'Không có tài khoản loại trừ',
        summaryCount: 'Loại trừ {count} tài khoản',
        selectedCount: 'Đã thêm {count} tài khoản loại trừ',
        clearAll: 'Xóa tất cả',
        alreadyAdded: 'Đã thêm',
        noSearchResults: 'Không tìm thấy tài khoản phù hợp trong phạm vi nhóm đã chọn',
        searchFailed: 'Không thể tìm tài khoản ứng viên',
      },
    },
    accounts: {
      platforms: { ollama_cloud: 'Ollama Cloud' },
      cnProviders: {
        schedulingThresholdCreateHint: 'Tùy chọn: đặt ngưỡng tự tạm dừng của nền tảng riêng cho tài khoản này (phần trăm sử dụng trong cửa sổ upstream). Không chọn để dùng cài đặt hệ thống.',
      },
      ollamaCloud: {
        accountMode: {
          title: 'Chế độ tài khoản',
          legacy: 'Kiểu cũ (cửa sổ cuộn)',
          legacyDesc: 'Đo lường và giám sát theo cửa sổ cuộn 5 giờ / 7 ngày chính thức',
          credits: 'Tín dụng (quỹ hàng tháng)',
          creditsDesc: 'Đo lường và giám sát theo quỹ tín dụng USD hàng tháng',
          monthlyCreditUsd: 'Tín dụng hàng tháng (USD)',
          monthlyCreditUsdPlaceholder: 'Ví dụ: 60',
          monthlyCreditUsdInvalid: 'Tín dụng hàng tháng phải là số dương',
        },
        monthlyPoolShort: 'Quỹ',
        eligibleReason: {
          platform_not_eligible: 'Nền tảng không nằm trong danh sách cho phép tra cứu mức sử dụng Ollama Cloud',
          wrong_account_type: 'Chỉ tài khoản API key hỗ trợ tra cứu mức sử dụng',
          unsupported_base_url: 'base_url không phải máy chủ ollama.com chính thức; không thể tra cứu mức sử dụng',
        },
      },
      openai: {
        codexRequestCompression: 'Nén yêu cầu Codex (zstd)',
        codexRequestCompressionDesc: 'Nén nội dung yêu cầu HTTP gửi tới endpoint ChatGPT Codex Responses bằng zstd, giống ứng dụng Codex chính thức khi đăng nhập bằng ChatGPT. Giảm đáng kể lưu lượng tải lên cho hội thoại dài. Không ảnh hưởng lưu lượng WebSocket và /compact.',
        codexVideoReadBridge: 'Cầu nối đọc video Codex (video_read)',
        codexVideoReadBridgeDesc: 'Kiểm soát việc tạm lưu MP4 trong bộ nhớ (/v1/files) và cầu nối video_read phía máy chủ cho các yêu cầu /v1/responses không truyền phát của tài khoản OpenAI OAuth kết nối trực tiếp. Chính sách cấp tài khoản được ưu tiên hơn cấu hình cấp kênh và toàn cục.',
        codexVideoReadBridgeApiKeyDesc: 'Kiểm soát việc tải tệp lên qua /v1/files và chuyển tiếp video_read cho các yêu cầu /v1/responses không truyền phát của tài khoản OpenAI API key có upstream là OAuth hoặc gateway hỗ trợ video_read. Mặc định tắt và không bao giờ tự động bật theo cấu hình cấp kênh hoặc toàn cục.',
        codexVideoReadBridgeInherit: 'Theo cấu hình kênh / toàn cục',
        codexVideoReadBridgeInheritDesc: 'Không đặt cấu hình ghi đè ở cấp tài khoản; sử dụng cấu hình cầu nối của kênh hoặc toàn cục.',
        codexVideoReadBridgeEnabled: 'Bật cầu nối đọc video',
        codexVideoReadBridgeEnabledDesc: 'Bật riêng việc tạm lưu qua /v1/files và cầu nối video_read phía máy chủ (đồng thời cho phép nhóm tương ứng ngay cả khi cấu hình mặc định toàn cục đang tắt).',
        codexVideoReadBridgeApiKeyEnabledDesc: 'Bật riêng việc tải tệp lên qua /v1/files và chuyển tiếp video_read qua /v1/responses cho tài khoản API key này (chỉ dùng khi upstream hỗ trợ video_read; đồng thời cho phép nhóm tương ứng ngay cả khi cấu hình mặc định toàn cục đang tắt).',
        codexVideoReadBridgeDisabled: 'Tắt cầu nối đọc video',
        codexVideoReadBridgeDisabledDesc: 'Loại trừ tài khoản này khỏi việc điều phối cầu nối video_read ngay cả khi đã bật ở cấp kênh hoặc toàn cục.',
        codexVideoReadBridgeApiKeyDisabledDesc: 'Mặc định tắt; tài khoản API key này không tham gia định tuyến video_read.',
        codexVideoReadBridgeBadgeInherit: 'Chính sách kênh / toàn cục',
        codexVideoReadBridgeBadgeEnabled: 'Cầu nối video đã bật',
        codexVideoReadBridgeBadgeDisabled: 'Cầu nối video đã tắt',
      },
      autoResetCredit: {
        condition5h: 'Kích hoạt theo 5 giờ',
        condition7d: 'Kích hoạt theo 7 ngày',
        conditionRequired: 'Chọn ít nhất một điều kiện đặt lại tự động.',
      },
      accessTokenExpired: 'Access Token đã hết hạn',
      usageAuthenticationFailed: 'Xác thực hạn mức thất bại',
    },
  },
  payment: {
    result: {
      title: 'Kết quả thanh toán',
    },
  },
}
